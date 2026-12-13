package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"auth-service/internal/dto"
	"auth-service/internal/store"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"
)

func (h *AuthHandler) SetupTOTP(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	secret, err := GenerateTOTPSecret()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	pendingKey := fmt.Sprintf("pending_totp:%s", sess.UserID)
	attemptsKey := fmt.Sprintf("pending_totp_attempts:%s", sess.UserID)
	if err := h.Store.SetPendingValue(r.Context(), pendingKey, secret, totpSetupTTL); err != nil {
		h.Logger.Error("failed to cache pending TOTP secret", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	_ = h.Store.DeleteKey(r.Context(), attemptsKey)

	otpauthURL := fmt.Sprintf("otpauth://totp/ExpenseMate:%s?secret=%s&issuer=ExpenseMate", user.Email, secret)

	if h.PrintMFACodes {
		if qr, qrErr := qrcode.New(otpauthURL, qrcode.Medium); qrErr == nil {
			h.Logger.Info("dev TOTP setup initiated", "user_id", sess.UserID, "qr_preview", qr.ToSmallString(false))
		}
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"secret":      secret,
		"otpauth_url": otpauthURL,
	})
}

func (h *AuthHandler) EnableTOTP(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.MFATOTPEnableRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	pendingKey := fmt.Sprintf("pending_totp:%s", sess.UserID)
	attemptsKey := fmt.Sprintf("pending_totp_attempts:%s", sess.UserID)

	secret, err := h.Store.GetPendingValue(r.Context(), pendingKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusBadRequest, "MFA setup session expired or not initiated")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	step, valid := ValidateTOTPCodeWithStep(secret, strings.TrimSpace(req.Code))
	if !valid {
		exceeded, _ := h.Store.IncrementAttempts(r.Context(), attemptsKey, maxOTPAttempts, totpSetupTTL)
		if exceeded {
			_ = h.Store.DeleteKey(r.Context(), pendingKey)
			_ = h.Store.DeleteKey(r.Context(), attemptsKey)
			writeError(w, http.StatusTooManyRequests, "Too many invalid TOTP attempts; setup invalidated")
			return
		}
		writeError(w, http.StatusUnauthorized, "Invalid code. Verification failed.")
		return
	}

	encryptedSecret, err := h.Cipher.Encrypt(secret)
	if err != nil {
		h.Logger.Error("failed to encrypt TOTP secret", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.UserRepo.EnableTOTP(r.Context(), sess.UserID, encryptedSecret); err != nil {
		h.Logger.Error("failed to enable TOTP in DB", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	_, _ = h.Store.CheckAndMarkTOTPUsed(r.Context(), sess.UserID, step)
	_ = h.Store.DeleteKey(r.Context(), pendingKey)
	_ = h.Store.DeleteKey(r.Context(), attemptsKey)

	if user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID); err == nil {
		h.publishEvent(r, user.Email, "enable_totp", nil)
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "TOTP Multi-factor authentication enabled successfully",
	})
}

func (h *AuthHandler) DisableTOTP(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.DisableMFARequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "Password confirmation is required")
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid password")
		return
	}

	if err := h.UserRepo.DisableTOTP(r.Context(), sess.UserID); err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.publishEvent(r, user.Email, "disable_totp", nil)
	writeJSON(w, http.StatusOK, map[string]string{
		"message": "TOTP Multi-factor authentication disabled successfully",
	})
}

func (h *AuthHandler) SetupEmailMFA(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	code, err := generateEmailCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	pendingKey := fmt.Sprintf("pending_email_mfa:%s", sess.UserID)
	if err := h.Store.SaveOTP(r.Context(), pendingKey, code, "", totpSetupTTL); err != nil {
		h.Logger.Error("failed to cache email MFA setup OTP", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if h.PrintMFACodes {
		h.Logger.Info("dev email MFA setup code generated", "email", user.Email, "code", code)
	}
	h.publishEvent(r, user.Email, "mfa_code", map[string]string{"code": code})

	writeJSON(w, http.StatusOK, map[string]string{"message": "Email verification code sent successfully"})
}

func (h *AuthHandler) EnableEmailMFA(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.MFAEmailEnableRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	pendingKey := fmt.Sprintf("pending_email_mfa:%s", sess.UserID)
	if _, err := h.Store.VerifyOTP(r.Context(), pendingKey, strings.TrimSpace(req.Code), maxOTPAttempts); err != nil {
		h.handleOTPError(w, err, "Email verification setup session expired or not initiated")
		return
	}

	if err := h.UserRepo.SetEmailMFA(r.Context(), sess.UserID, true); err != nil {
		h.Logger.Error("failed to enable email MFA", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID); err == nil {
		h.publishEvent(r, user.Email, "enable_email_2fa", nil)
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Email Multi-factor authentication enabled successfully",
	})
}

func (h *AuthHandler) DisableEmailMFA(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.DisableMFARequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "Password confirmation is required")
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid password")
		return
	}

	if err := h.UserRepo.SetEmailMFA(r.Context(), sess.UserID, false); err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.publishEvent(r, user.Email, "disable_email_2fa", nil)
	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Email Multi-factor authentication disabled successfully",
	})
}
