package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"auth-service/internal/crypto"
	"auth-service/internal/database"
	"auth-service/internal/dto"
	"auth-service/internal/repository"
	"auth-service/internal/store"

	"golang.org/x/crypto/bcrypt"
)

type publishedEvent struct {
	RoutingKey string
	Email      string
	EventType  string
	Metadata   map[string]string
}

type fakePublisher struct {
	mu     sync.Mutex
	events []publishedEvent
}

func (f *fakePublisher) PublishNotification(_ context.Context, routingKey, email, eventType string, metadata map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, publishedEvent{
		RoutingKey: routingKey,
		Email:      email,
		EventType:  eventType,
		Metadata:   metadata,
	})
	return nil
}

func (f *fakePublisher) Close(_ context.Context) error { return nil }

type fakeUserRepo struct {
	mu         sync.Mutex
	usersByID  map[string]*database.User
	idByEmail  map[string]string
	nextID     int
	acceptErr  error
	rejectErr  error
	pingErr    error
}

func newFakeUserRepo() *fakeUserRepo {
	return &fakeUserRepo{
		usersByID: make(map[string]*database.User),
		idByEmail: make(map[string]string),
	}
}

func (r *fakeUserRepo) addUser(id, email, password string, verified bool) *database.User {
	hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	u := &database.User{
		ID:           id,
		Email:        email,
		PasswordHash: string(hash),
		Role:         "user",
		IsVerified:   verified,
		Name:         "Test User",
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usersByID[id] = u
	r.idByEmail[email] = id
	return u
}

func (r *fakeUserRepo) Ping(_ context.Context) error { return r.pingErr }

func (r *fakeUserRepo) CreateUser(_ context.Context, email, passwordHash, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.idByEmail[email]; exists {
		return repository.ErrConflict
	}
	r.nextID++
	id := "user-" + string(rune('0'+r.nextID))
	r.usersByID[id] = &database.User{ID: id, Email: email, PasswordHash: passwordHash, Name: name, Role: "user"}
	r.idByEmail[email] = id
	return nil
}

func (r *fakeUserRepo) VerifyUser(_ context.Context, email string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.idByEmail[email]
	if !ok {
		return repository.ErrNotFound
	}
	r.usersByID[id].IsVerified = true
	return nil
}

func (r *fakeUserRepo) GetUserByEmail(_ context.Context, email string) (*database.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.idByEmail[email]
	if !ok {
		return nil, repository.ErrNotFound
	}
	u := *r.usersByID[id]
	return &u, nil
}

func (r *fakeUserRepo) GetUserByID(_ context.Context, id string) (*database.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.usersByID[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (r *fakeUserRepo) GetVerifiedUserByEmail(_ context.Context, email string) (*dto.UserSearchResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.idByEmail[email]
	if !ok || !r.usersByID[id].IsVerified {
		return nil, repository.ErrNotFound
	}
	u := r.usersByID[id]
	return &dto.UserSearchResponse{UserID: u.ID, Email: u.Email, Name: u.Name, AvatarURL: u.AvatarURL}, nil
}

func (r *fakeUserRepo) EmailExists(_ context.Context, email string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.idByEmail[email]
	return ok, nil
}

func (r *fakeUserRepo) UpdatePasswordByEmail(_ context.Context, email, passwordHash string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.idByEmail[email]
	if !ok {
		return repository.ErrNotFound
	}
	r.usersByID[id].PasswordHash = passwordHash
	r.usersByID[id].IsVerified = true
	return nil
}

func (r *fakeUserRepo) UpdatePasswordByID(_ context.Context, userID, passwordHash string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.usersByID[userID]
	if !ok {
		return repository.ErrNotFound
	}
	u.PasswordHash = passwordHash
	return nil
}

func (r *fakeUserRepo) EnableTOTP(_ context.Context, userID, encryptedSecret string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := r.usersByID[userID]
	u.TOTPSecret = sql.NullString{String: encryptedSecret, Valid: true}
	u.TOTPEnabled = true
	return nil
}

func (r *fakeUserRepo) DisableTOTP(_ context.Context, userID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := r.usersByID[userID]
	u.TOTPSecret = sql.NullString{}
	u.TOTPEnabled = false
	return nil
}

func (r *fakeUserRepo) SetEmailMFA(_ context.Context, userID string, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usersByID[userID].EmailMFAEnabled = enabled
	return nil
}

func (r *fakeUserRepo) UpdateName(_ context.Context, userID, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usersByID[userID].Name = name
	return nil
}

func (r *fakeUserRepo) UpdateAvatar(_ context.Context, userID, avatarURL string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usersByID[userID].AvatarURL = avatarURL
	return nil
}

func (r *fakeUserRepo) UpdateEmail(_ context.Context, userID, newEmail string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existingID, ok := r.idByEmail[newEmail]; ok && existingID != userID {
		return repository.ErrConflict
	}
	u := r.usersByID[userID]
	delete(r.idByEmail, u.Email)
	u.Email = newEmail
	r.idByEmail[newEmail] = userID
	return nil
}

func (r *fakeUserRepo) IsBlocked(_ context.Context, _, _ string) (bool, error)               { return false, nil }
func (r *fakeUserRepo) AreFriends(_ context.Context, _, _ string) (bool, error)              { return false, nil }
func (r *fakeUserRepo) HasPendingFriendRequest(_ context.Context, _, _ string) (bool, error) { return false, nil }
func (r *fakeUserRepo) UpsertFriendRequest(_ context.Context, _, _ string) error             { return nil }
func (r *fakeUserRepo) AcceptFriendRequest(_ context.Context, _, _ string) error             { return r.acceptErr }
func (r *fakeUserRepo) RejectFriendRequest(_ context.Context, _, _ string) error             { return r.rejectErr }
func (r *fakeUserRepo) BlockUser(_ context.Context, _, _ string) error                       { return nil }
func (r *fakeUserRepo) UnblockUser(_ context.Context, _, _ string) error                     { return nil }
func (r *fakeUserRepo) ListFriends(_ context.Context, _ string) ([]dto.UserSearchResponse, error) {
	return []dto.UserSearchResponse{}, nil
}
func (r *fakeUserRepo) ListBlockedUsers(_ context.Context, _ string) ([]dto.UserSearchResponse, error) {
	return []dto.UserSearchResponse{}, nil
}
func (r *fakeUserRepo) ListFriendRequests(_ context.Context, _ string) ([]dto.FriendRequestResponse, error) {
	return []dto.FriendRequestResponse{}, nil
}

type fakeStore struct {
	mu           sync.Mutex
	sessions     map[string]*store.SessionData
	userSessions map[string]map[string]struct{}
	tempLogins   map[string]*store.TempLoginData
	otps         map[string]*store.OTPRecord
	pending      map[string]string
	attempts     map[string]int
	usedTOTP     map[string]struct{}
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		sessions:     make(map[string]*store.SessionData),
		userSessions: make(map[string]map[string]struct{}),
		tempLogins:   make(map[string]*store.TempLoginData),
		otps:         make(map[string]*store.OTPRecord),
		pending:      make(map[string]string),
		attempts:     make(map[string]int),
		usedTOTP:     make(map[string]struct{}),
	}
}

func (s *fakeStore) Ping(_ context.Context) error { return nil }

func (s *fakeStore) SaveSession(_ context.Context, sessionID, userID, email string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sessionID] = &store.SessionData{UserID: userID, Email: email}
	if s.userSessions[userID] == nil {
		s.userSessions[userID] = make(map[string]struct{})
	}
	s.userSessions[userID][sessionID] = struct{}{}
	return nil
}

func (s *fakeStore) GetSession(_ context.Context, sessionID string) (*store.SessionData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.sessions[sessionID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *d
	return &cp, nil
}

func (s *fakeStore) DeleteSession(_ context.Context, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.sessions[sessionID]; ok {
		delete(s.userSessions[d.UserID], sessionID)
		delete(s.sessions, sessionID)
	}
	return nil
}

func (s *fakeStore) RevokeAllUserSessions(_ context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sid := range s.userSessions[userID] {
		delete(s.sessions, sid)
	}
	delete(s.userSessions, userID)
	return nil
}

func (s *fakeStore) UpdateUserSessionsEmail(_ context.Context, userID, newEmail string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sid := range s.userSessions[userID] {
		if sess, ok := s.sessions[sid]; ok {
			sess.Email = newEmail
		}
	}
	return nil
}

func (s *fakeStore) SaveTempLogin(_ context.Context, tempToken string, data *store.TempLoginData, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *data
	s.tempLogins[tempToken] = &cp
	return nil
}

func (s *fakeStore) GetTempLogin(_ context.Context, tempToken string) (*store.TempLoginData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.tempLogins[tempToken]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *d
	return &cp, nil
}

func (s *fakeStore) RecordFailedTempLogin(_ context.Context, tempToken string, maxAttempts int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.tempLogins[tempToken]
	if !ok {
		return store.ErrNotFound
	}
	d.Attempts++
	if d.Attempts >= maxAttempts {
		delete(s.tempLogins, tempToken)
		return store.ErrOTPMaxAttempts
	}
	return nil
}

func (s *fakeStore) DeleteTempLogin(_ context.Context, tempToken string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tempLogins, tempToken)
	return nil
}

func (s *fakeStore) SaveOTP(_ context.Context, key, code, meta string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.otps[key] = &store.OTPRecord{Code: code, Meta: meta}
	return nil
}

func (s *fakeStore) VerifyOTP(_ context.Context, key, providedCode string, maxAttempts int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.otps[key]
	if !ok {
		return "", store.ErrNotFound
	}
	if rec.Code == providedCode {
		delete(s.otps, key)
		return rec.Meta, nil
	}
	rec.Attempts++
	if rec.Attempts >= maxAttempts {
		delete(s.otps, key)
		return "", store.ErrOTPMaxAttempts
	}
	return "", store.ErrInvalidOTP
}

func (s *fakeStore) SetPendingValue(_ context.Context, key, value string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[key] = value
	return nil
}

func (s *fakeStore) GetPendingValue(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.pending[key]
	if !ok {
		return "", store.ErrNotFound
	}
	return v, nil
}

func (s *fakeStore) DeleteKey(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, key)
	delete(s.attempts, key)
	return nil
}

func (s *fakeStore) IncrementAttempts(_ context.Context, key string, maxAttempts int, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts[key]++
	return s.attempts[key] >= maxAttempts, nil
}

func (s *fakeStore) CheckAndMarkTOTPUsed(_ context.Context, userID string, step int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := userID + ":" + string(rune(step))
	if _, exists := s.usedTOTP[k]; exists {
		return true, nil
	}
	s.usedTOTP[k] = struct{}{}
	return false, nil
}

func setupTestAuthHandler(t *testing.T) (*AuthHandler, *fakeUserRepo, *fakeStore, *fakePublisher, http.Handler) {
	t.Helper()
	repo := newFakeUserRepo()
	st := newFakeStore()
	pub := &fakePublisher{}
	cipher, err := crypto.NewCipher("test-encryption-key-32-bytes-ok")
	if err != nil {
		t.Fatalf("failed to create cipher: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewAuthHandler(repo, repo, st, pub, cipher, false, false, "internal-secret", logger)
	return h, repo, st, pub, h.Routes()
}

func doJSONReq(router http.Handler, method, path string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestOTPBruteForceLockout(t *testing.T) {
	_, repo, _, _, router := setupTestAuthHandler(t)
	repo.addUser("u1", "alice@example.com", "Password123!", false)

	// Register another user and test VerifyRegister lockout
	rec := doJSONReq(router, http.MethodPost, "/register", dto.RegisterRequest{
		Email: "bob@example.com", Password: "Password123!", Name: "Bob",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", rec.Code, rec.Body.String())
	}

	for i := 1; i < maxOTPAttempts; i++ {
		r := doJSONReq(router, http.MethodPost, "/register/verify", dto.VerifyRegisterRequest{
			Email: "bob@example.com", Code: "000000",
		})
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i, r.Code)
		}
	}

	rLocked := doJSONReq(router, http.MethodPost, "/register/verify", dto.VerifyRegisterRequest{
		Email: "bob@example.com", Code: "000000",
	})
	if rLocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on max attempts, got %d", rLocked.Code)
	}
}

func TestEmailMFAPublishesNotificationEvents(t *testing.T) {
	_, repo, st, pub, router := setupTestAuthHandler(t)
	u := repo.addUser("u1", "alice@example.com", "Password123!", true)
	u.EmailMFAEnabled = true
	_ = st.SaveSession(context.Background(), "sess-1", u.ID, u.Email, time.Hour)

	// 1. SetupEmailMFA must publish mfa_code
	r1 := doJSONReq(router, http.MethodPost, "/mfa/email/setup", nil, &http.Cookie{Name: "session_id", Value: "sess-1"})
	if r1.Code != http.StatusOK {
		t.Fatalf("SetupEmailMFA expected 200, got %d", r1.Code)
	}

	// 2. Login with email-only MFA must publish mfa_code
	r2 := doJSONReq(router, http.MethodPost, "/login", dto.LoginRequest{
		Email: "alice@example.com", Password: "Password123!",
	})
	if r2.Code != http.StatusOK {
		t.Fatalf("Login expected 200, got %d", r2.Code)
	}
	var mfaResp dto.MFARequiredResponse
	_ = json.Unmarshal(r2.Body.Bytes(), &mfaResp)

	// 3. SelectMFA with method=email must publish mfa_code
	r3 := doJSONReq(router, http.MethodPost, "/login/select-mfa", dto.SelectMFARequest{
		TempToken: mfaResp.TempToken, Method: "email",
	})
	if r3.Code != http.StatusOK {
		t.Fatalf("SelectMFA expected 200, got %d", r3.Code)
	}

	pub.mu.Lock()
	defer pub.mu.Unlock()
	if len(pub.events) != 3 {
		t.Fatalf("expected 3 mfa_code events published, got %d", len(pub.events))
	}
	for i, ev := range pub.events {
		if ev.EventType != "mfa_code" || ev.RoutingKey != "auth.mfa_code" || ev.Metadata["code"] == "" {
			t.Errorf("event %d invalid: %+v", i, ev)
		}
	}
}

func TestTOTPEncryptedAtRestAndReplayProtected(t *testing.T) {
	h, repo, st, _, router := setupTestAuthHandler(t)
	u := repo.addUser("u1", "totp@example.com", "Password123!", true)
	_ = st.SaveSession(context.Background(), "sess-1", u.ID, u.Email, time.Hour)

	// Setup TOTP
	recSetup := doJSONReq(router, http.MethodPost, "/mfa/totp/setup", nil, &http.Cookie{Name: "session_id", Value: "sess-1"})
	if recSetup.Code != http.StatusOK {
		t.Fatalf("SetupTOTP failed: %d", recSetup.Code)
	}
	var setupBody map[string]string
	_ = json.Unmarshal(recSetup.Body.Bytes(), &setupBody)
	secret := setupBody["secret"]

	code, _ := GenerateTOTPCode(secret, time.Now().Unix()/30)

	// Enable TOTP
	recEnable := doJSONReq(router, http.MethodPost, "/mfa/totp/enable", dto.MFATOTPEnableRequest{Code: code}, &http.Cookie{Name: "session_id", Value: "sess-1"})
	if recEnable.Code != http.StatusOK {
		t.Fatalf("EnableTOTP failed: %d %s", recEnable.Code, recEnable.Body.String())
	}

	// Verify DB secret is encrypted (not equal to plaintext secret)
	storedUser, _ := repo.GetUserByID(context.Background(), u.ID)
	if !strings.HasPrefix(storedUser.TOTPSecret.String, "enc:v1:") || storedUser.TOTPSecret.String == secret {
		t.Fatalf("expected encrypted TOTP secret in DB, got %q", storedUser.TOTPSecret.String)
	}
	if dec, err := h.Cipher.Decrypt(storedUser.TOTPSecret.String); err != nil || dec != secret {
		t.Fatalf("Cipher.Decrypt failed to recover original secret: %v", err)
	}

	// Login -> get temp token -> VerifyLogin with SAME code in same window MUST be rejected as replay
	recLogin := doJSONReq(router, http.MethodPost, "/login", dto.LoginRequest{Email: u.Email, Password: "Password123!"})
	var mfaResp dto.MFARequiredResponse
	_ = json.Unmarshal(recLogin.Body.Bytes(), &mfaResp)

	recReplay := doJSONReq(router, http.MethodPost, "/login/verify", dto.VerifyRequest{
		TempToken: mfaResp.TempToken, Method: "totp", Code: code,
	})
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("expected replay rejection 401, got %d (%s)", recReplay.Code, recReplay.Body.String())
	}
}

func TestDisableMFARequiresPassword(t *testing.T) {
	_, repo, st, _, router := setupTestAuthHandler(t)
	u := repo.addUser("u1", "mfa@example.com", "Password123!", true)
	u.TOTPEnabled = true
	u.EmailMFAEnabled = true
	_ = st.SaveSession(context.Background(), "sess-1", u.ID, u.Email, time.Hour)
	cookie := &http.Cookie{Name: "session_id", Value: "sess-1"}

	if rec := doJSONReq(router, http.MethodPost, "/mfa/totp/disable", dto.DisableMFARequest{Password: "wrong"}, cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("DisableTOTP with wrong password: expected 401, got %d", rec.Code)
	}
	if rec := doJSONReq(router, http.MethodPost, "/mfa/email/disable", dto.DisableMFARequest{}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("DisableEmailMFA without password: expected 400, got %d", rec.Code)
	}
	if rec := doJSONReq(router, http.MethodPost, "/mfa/totp/disable", dto.DisableMFARequest{Password: "Password123!"}, cookie); rec.Code != http.StatusOK {
		t.Errorf("DisableTOTP with valid password: expected 200, got %d", rec.Code)
	}
}

func TestPasswordResetAndChangeRevokeSessions(t *testing.T) {
	_, repo, st, pub, router := setupTestAuthHandler(t)
	u := repo.addUser("u1", "reset@example.com", "OldPassword1!", true)
	_ = st.SaveSession(context.Background(), "stolen-sess", u.ID, u.Email, time.Hour)
	_ = st.SaveSession(context.Background(), "active-sess", u.ID, u.Email, time.Hour)

	// Change password must revoke stolen-sess and issue fresh session for caller
	recChg := doJSONReq(router, http.MethodPost, "/password/change", dto.PasswordChangeRequest{
		OldPassword: "OldPassword1!", NewPassword: "NewPassword2!",
	}, &http.Cookie{Name: "session_id", Value: "active-sess"})
	if recChg.Code != http.StatusOK {
		t.Fatalf("ChangePassword failed: %d", recChg.Code)
	}
	if _, err := st.GetSession(context.Background(), "stolen-sess"); err == nil {
		t.Fatalf("expected stolen-sess to be revoked after password change")
	}

	// Request & Verify password reset revokes remaining sessions
	_ = st.SaveSession(context.Background(), "other-sess", u.ID, u.Email, time.Hour)
	_ = doJSONReq(router, http.MethodPost, "/password-reset/request", dto.PasswordResetRequest{Email: u.Email})

	pub.mu.Lock()
	var resetCode string
	for _, ev := range pub.events {
		if ev.EventType == "forgot_password" {
			resetCode = ev.Metadata["code"]
		}
	}
	pub.mu.Unlock()

	recReset := doJSONReq(router, http.MethodPost, "/password-reset/verify", dto.PasswordResetVerifyRequest{
		Email: u.Email, Code: resetCode, NewPassword: "ResetPassword3!",
	})
	if recReset.Code != http.StatusOK {
		t.Fatalf("VerifyPasswordReset failed: %d %s", recReset.Code, recReset.Body.String())
	}
	if _, err := st.GetSession(context.Background(), "other-sess"); err == nil {
		t.Fatalf("expected all user sessions to be revoked after password reset")
	}
}

func TestEmailChangePropagatesToSessions(t *testing.T) {
	_, repo, st, pub, router := setupTestAuthHandler(t)
	u := repo.addUser("u1", "old@example.com", "Password123!", true)
	repo.addUser("u2", "taken@example.com", "Password123!", true)
	_ = st.SaveSession(context.Background(), "sess-1", u.ID, u.Email, time.Hour)
	cookie := &http.Cookie{Name: "session_id", Value: "sess-1"}

	if rDup := doJSONReq(router, http.MethodPost, "/profile/change-email/request", dto.RequestEmailChangeRequest{NewEmail: "taken@example.com"}, cookie); rDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 for taken email, got %d", rDup.Code)
	}

	rReq := doJSONReq(router, http.MethodPost, "/profile/change-email/request", dto.RequestEmailChangeRequest{NewEmail: "new@example.com"}, cookie)
	if rReq.Code != http.StatusOK {
		t.Fatalf("RequestEmailChange failed: %d", rReq.Code)
	}

	pub.mu.Lock()
	code := pub.events[len(pub.events)-1].Metadata["code"]
	pub.mu.Unlock()

	rVer := doJSONReq(router, http.MethodPost, "/profile/change-email/verify", dto.VerifyEmailChangeRequest{Code: code}, cookie)
	if rVer.Code != http.StatusOK {
		t.Fatalf("VerifyEmailChange failed: %d %s", rVer.Code, rVer.Body.String())
	}

	sess, _ := st.GetSession(context.Background(), "sess-1")
	if sess.Email != "new@example.com" {
		t.Errorf("expected session email updated to new@example.com, got %q", sess.Email)
	}
}

func TestInternalResolveUserAndFriendErrors(t *testing.T) {
	_, repo, st, _, router := setupTestAuthHandler(t)
	repo.addUser("u1", "verified@example.com", "Password123!", true)
	_ = st.SaveSession(context.Background(), "sess-1", "u1", "verified@example.com", time.Hour)

	// Missing internal token -> 401
	reqUnauth := httptest.NewRequest(http.MethodGet, "/internal/users/resolve?email=verified@example.com", nil)
	recUnauth := httptest.NewRecorder()
	router.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without internal token, got %d", recUnauth.Code)
	}

	// Valid internal token -> 200
	reqAuth := httptest.NewRequest(http.MethodGet, "/internal/users/resolve?email=verified@example.com", nil)
	reqAuth.Header.Set("X-Internal-Token", "internal-secret")
	recAuth := httptest.NewRecorder()
	router.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid internal token, got %d", recAuth.Code)
	}

	// Already processed friend request -> 400
	repo.acceptErr = repository.ErrAlreadyProcessed
	recAcc := doJSONReq(router, http.MethodPost, "/friends/accept", dto.AcceptFriendRequest{RequestID: "req-1"}, &http.Cookie{Name: "session_id", Value: "sess-1"})
	if recAcc.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for already processed request, got %d", recAcc.Code)
	}
}
