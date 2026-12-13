package auth

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"auth-service/internal/crypto"
	"auth-service/internal/rabbitmq"
	"auth-service/internal/repository"
	"auth-service/internal/store"
)

const (
	maxBodyBytes   = 1 << 20 // 1 MiB
	maxOTPAttempts = 5
	sessionTTL     = 7 * 24 * time.Hour
	otpTTL         = 15 * time.Minute
	tempLoginTTL   = 5 * time.Minute
	totpSetupTTL   = 10 * time.Minute
)

type AuthHandler struct {
	UserRepo         repository.UserRepository
	SocialRepo       repository.SocialRepository
	Store            store.SessionStore
	Publisher        rabbitmq.EventPublisher
	Cipher           *crypto.Cipher
	PrintMFACodes    bool
	CookieSecure     bool
	InternalAPIToken string
	Logger           *slog.Logger
}

func NewAuthHandler(
	userRepo repository.UserRepository,
	socialRepo repository.SocialRepository,
	sessionStore store.SessionStore,
	publisher rabbitmq.EventPublisher,
	cipher *crypto.Cipher,
	printMFACodes bool,
	cookieSecure bool,
	internalToken string,
	logger *slog.Logger,
) *AuthHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &AuthHandler{
		UserRepo:         userRepo,
		SocialRepo:       socialRepo,
		Store:            sessionStore,
		Publisher:        publisher,
		Cipher:           cipher,
		PrintMFACodes:    printMFACodes,
		CookieSecure:     cookieSecure,
		InternalAPIToken: internalToken,
		Logger:           logger,
	}
}

func (h *AuthHandler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /register", h.Register)
	mux.HandleFunc("POST /register/verify", h.VerifyRegister)
	mux.HandleFunc("POST /login", h.Login)
	mux.HandleFunc("POST /login/select-mfa", h.SelectMFA)
	mux.HandleFunc("POST /login/verify", h.VerifyLogin)
	mux.HandleFunc("POST /mfa/totp/setup", h.SetupTOTP)
	mux.HandleFunc("POST /mfa/totp/enable", h.EnableTOTP)
	mux.HandleFunc("POST /mfa/totp/disable", h.DisableTOTP)
	mux.HandleFunc("POST /mfa/email/setup", h.SetupEmailMFA)
	mux.HandleFunc("POST /mfa/email/enable", h.EnableEmailMFA)
	mux.HandleFunc("POST /mfa/email/disable", h.DisableEmailMFA)
	mux.HandleFunc("POST /logout", h.Logout)
	mux.HandleFunc("GET /status", h.Status)
	mux.HandleFunc("POST /password-reset/request", h.RequestPasswordReset)
	mux.HandleFunc("POST /password-reset/verify", h.VerifyPasswordReset)
	mux.HandleFunc("POST /password/change", h.ChangePassword)

	// Profile management endpoints
	mux.HandleFunc("POST /profile/change-name", h.ChangeName)
	mux.HandleFunc("POST /profile/change-avatar", h.ChangeAvatar)
	mux.HandleFunc("POST /profile/change-email/request", h.RequestEmailChange)
	mux.HandleFunc("POST /profile/change-email/verify", h.VerifyEmailChange)

	// Friends and blocking management endpoints
	mux.HandleFunc("GET /friends/search", h.SearchFriend)
	mux.HandleFunc("POST /friends/request", h.SendFriendRequest)
	mux.HandleFunc("POST /friends/accept", h.AcceptFriendRequest)
	mux.HandleFunc("POST /friends/reject", h.RejectFriendRequest)
	mux.HandleFunc("POST /friends/block", h.BlockUser)
	mux.HandleFunc("POST /friends/unblock", h.UnblockUser)
	mux.HandleFunc("GET /friends/list", h.ListFriends)
	mux.HandleFunc("GET /friends/blocked", h.ListBlockedUsers)
	mux.HandleFunc("GET /friends/requests", h.ListFriendRequests)

	// Internal service-to-service endpoints (blocked externally by api-gateway)
	mux.HandleFunc("GET /internal/users/resolve", h.ResolveUserByEmail)

	mux.HandleFunc("GET /health", h.Health)
	return mux
}

func (h *AuthHandler) Health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	dbStatus := "OK"
	if err := h.UserRepo.Ping(ctx); err != nil {
		dbStatus = "DOWN"
	}

	redisStatus := "OK"
	if err := h.Store.Ping(ctx); err != nil {
		redisStatus = "DOWN"
	}

	overall := "UP"
	code := http.StatusOK
	if dbStatus == "DOWN" || redisStatus == "DOWN" {
		overall = "DOWN"
		code = http.StatusServiceUnavailable
	}

	writeJSON(w, code, map[string]string{
		"status":   overall,
		"postgres": dbStatus,
		"redis":    redisStatus,
	})
}

func generateSecureToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func generateEmailCode() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	num := binary.BigEndian.Uint32(b)%900000 + 100000
	return fmt.Sprintf("%06d", num), nil
}

func normalizeEmail(email string) string {
	return strings.TrimSpace(strings.ToLower(email))
}

func isValidEmail(email string) bool {
	if email == "" || len(email) > 254 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil {
		return false
	}
	return strings.EqualFold(addr.Address, email)
}

func (h *AuthHandler) getAuthenticatedUser(r *http.Request) (*store.SessionData, error) {
	cookie, err := r.Cookie("session_id")
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return nil, fmt.Errorf("session cookie missing")
	}
	sess, err := h.Store.GetSession(r.Context(), cookie.Value)
	if err != nil {
		return nil, fmt.Errorf("session invalid or expired")
	}
	return sess, nil
}

func (h *AuthHandler) setSessionCookie(w http.ResponseWriter, sessionID string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    sessionID,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   h.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *AuthHandler) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *AuthHandler) publishEvent(r *http.Request, email, eventType string, metadata map[string]string) {
	if h.Publisher == nil {
		return
	}
	meta := make(map[string]string, len(metadata)+1)
	for k, v := range metadata {
		meta[k] = v
	}
	if reqID := r.Header.Get("X-Request-ID"); reqID != "" {
		meta["request_id"] = reqID
	}
	routingKey := "auth." + eventType
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.Publisher.PublishNotification(ctx, routingKey, email, eventType, meta); err != nil {
		h.Logger.Error("failed to enqueue notification event", "routing_key", routingKey, "email", email, "error", err, "request_id", r.Header.Get("X-Request-ID"))
	}
}

func (h *AuthHandler) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (h *AuthHandler) handleOTPError(w http.ResponseWriter, err error, expiredMsg string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusBadRequest, expiredMsg)
	case errors.Is(err, store.ErrInvalidOTP):
		writeError(w, http.StatusUnauthorized, "Invalid verification code")
	case errors.Is(err, store.ErrOTPMaxAttempts):
		writeError(w, http.StatusTooManyRequests, "Too many invalid attempts; verification code invalidated")
	default:
		h.Logger.Error("otp verification store error", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
	}
}
