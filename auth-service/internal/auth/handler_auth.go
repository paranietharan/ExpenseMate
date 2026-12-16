package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"auth-service/internal/dto"
	"auth-service/internal/repository"
	"auth-service/internal/store"

	"golang.org/x/crypto/bcrypt"
)

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req dto.RegisterRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Email = normalizeEmail(req.Email)
	req.Name = strings.TrimSpace(req.Name)
	if !isValidEmail(req.Email) || len(req.Password) < 8 || req.Name == "" || len(req.Name) > 255 {
		writeError(w, http.StatusBadRequest, "Valid email, name, and password (min 8 characters) are required")
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.UserRepo.CreateUser(r.Context(), req.Email, string(hashedPassword), req.Name); err != nil {
		if errors.Is(err, repository.ErrConflict) {
			writeError(w, http.StatusConflict, "User already exists")
			return
		}
		h.Logger.Error("failed to register user", "error", err, "request_id", r.Header.Get("X-Request-ID"))
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	code, err := generateEmailCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	pendingKey := fmt.Sprintf("pending_registration_verify:%s", req.Email)
	if err := h.Store.SaveOTP(r.Context(), pendingKey, code, "", otpTTL); err != nil {
		h.Logger.Error("failed to cache registration OTP", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if h.PrintMFACodes {
		h.Logger.Info("dev verification code generated", "flow", "register", "email", req.Email, "code", code)
	}

	h.publishEvent(r, req.Email, "register", map[string]string{"code": code})
	writeJSON(w, http.StatusCreated, map[string]string{"message": "Registration successful. Please verify your email."})
}

func (h *AuthHandler) VerifyRegister(w http.ResponseWriter, r *http.Request) {
	var req dto.VerifyRegisterRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Email = normalizeEmail(req.Email)
	req.Code = strings.TrimSpace(req.Code)
	if req.Email == "" || req.Code == "" {
		writeError(w, http.StatusBadRequest, "Email and verification code are required")
		return
	}

	pendingKey := fmt.Sprintf("pending_registration_verify:%s", req.Email)
	if _, err := h.Store.VerifyOTP(r.Context(), pendingKey, req.Code, maxOTPAttempts); err != nil {
		h.handleOTPError(w, err, "Verification code expired or not found")
		return
	}

	if err := h.UserRepo.VerifyUser(r.Context(), req.Email); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		h.Logger.Error("failed to verify user email", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.publishEvent(r, req.Email, "welcome", nil)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Email verified successfully. You can now login."})
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req dto.LoginRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Email = normalizeEmail(req.Email)
	user, err := h.UserRepo.GetUserByEmail(r.Context(), req.Email)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "Invalid credentials")
			return
		}
		h.Logger.Error("database query error during login", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid credentials")
		return
	}

	if !user.IsVerified {
		code, err := generateEmailCode()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		pendingKey := fmt.Sprintf("pending_registration_verify:%s", req.Email)
		if err := h.Store.SaveOTP(r.Context(), pendingKey, code, "", otpTTL); err != nil {
			h.Logger.Error("failed to cache registration OTP on unverified login", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		if h.PrintMFACodes {
			h.Logger.Info("dev verification code generated", "flow", "register", "email", req.Email, "code", code)
		}
		h.publishEvent(r, req.Email, "register", map[string]string{"code": code})
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":                 "Account not verified. A verification code has been sent to your email.",
			"verification_required": true,
			"email":                 req.Email,
		})
		return
	}

	if user.TOTPEnabled || user.EmailMFAEnabled {
		tempToken, err := generateSecureToken()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}

		var methods []string
		if user.TOTPEnabled {
			methods = append(methods, "totp")
		}
		if user.EmailMFAEnabled {
			methods = append(methods, "email")
		}

		tempData := &store.TempLoginData{
			UserID:  user.ID,
			Methods: methods,
		}

		if !user.TOTPEnabled && user.EmailMFAEnabled {
			tempData.SelectedMethod = "email"
			code, err := generateEmailCode()
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Internal server error")
				return
			}
			tempData.EmailCode = code
			if h.PrintMFACodes {
				h.Logger.Info("dev email MFA code generated", "flow", "login", "email", user.Email, "code", code)
			}
			h.publishEvent(r, user.Email, "mfa_code", map[string]string{"code": code})
		}

		if err := h.Store.SaveTempLogin(r.Context(), tempToken, tempData, tempLoginTTL); err != nil {
			h.Logger.Error("failed to save temp login session", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}

		writeJSON(w, http.StatusOK, dto.MFARequiredResponse{
			MFARequired: true,
			TempToken:   tempToken,
			Methods:     methods,
		})
		return
	}

	sessionID, err := generateSecureToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if err := h.Store.SaveSession(r.Context(), sessionID, user.ID, user.Email, sessionTTL); err != nil {
		h.Logger.Error("failed to save session", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.setSessionCookie(w, sessionID)
	h.publishEvent(r, user.Email, "login", nil)
	writeJSON(w, http.StatusOK, dto.LoginResponse{
		Message: "Login successful",
		UserID:  user.ID,
	})
}

func (h *AuthHandler) SelectMFA(w http.ResponseWriter, r *http.Request) {
	var req dto.SelectMFARequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.TempToken == "" || (req.Method != "totp" && req.Method != "email") {
		writeError(w, http.StatusBadRequest, "Invalid temp token or method selection")
		return
	}

	tempData, err := h.Store.GetTempLogin(r.Context(), req.TempToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid or expired MFA session")
		return
	}

	allowed := false
	for _, m := range tempData.Methods {
		if m == req.Method {
			allowed = true
			break
		}
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "Selected method not enabled for this user")
		return
	}

	tempData.SelectedMethod = req.Method
	if req.Method == "email" {
		user, err := h.UserRepo.GetUserByID(r.Context(), tempData.UserID)
		if err != nil {
			h.Logger.Error("failed to load user for email MFA", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		code, err := generateEmailCode()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		tempData.EmailCode = code
		if h.PrintMFACodes {
			h.Logger.Info("dev email MFA code generated", "flow", "select-mfa", "email", user.Email, "code", code)
		}
		h.publishEvent(r, user.Email, "mfa_code", map[string]string{"code": code})
	}

	if err := h.Store.SaveTempLogin(r.Context(), req.TempToken, tempData, tempLoginTTL); err != nil {
		h.Logger.Error("failed to update temp login session", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": fmt.Sprintf("MFA method %s selected successfully", req.Method),
	})
}

func (h *AuthHandler) VerifyLogin(w http.ResponseWriter, r *http.Request) {
	var req dto.VerifyRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.TempToken == "" {
		writeError(w, http.StatusBadRequest, "Missing temp token")
		return
	}

	tempData, err := h.Store.GetTempLogin(r.Context(), req.TempToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid or expired MFA session")
		return
	}

	method := req.Method
	if method == "" {
		if tempData.SelectedMethod != "" {
			method = tempData.SelectedMethod
		} else if len(tempData.Methods) == 1 {
			method = tempData.Methods[0]
		} else {
			writeError(w, http.StatusBadRequest, "Multiple MFA methods available. You must select a method first.")
			return
		}
	}

	methodAllowed := false
	for _, m := range tempData.Methods {
		if m == method {
			methodAllowed = true
			break
		}
	}
	if !methodAllowed {
		writeError(w, http.StatusForbidden, "Selected method not enabled for this user")
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), tempData.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	switch method {
	case "totp":
		if req.Code == "" {
			writeError(w, http.StatusUnauthorized, "Missing TOTP code")
			return
		}
		if !user.TOTPSecret.Valid {
			writeError(w, http.StatusUnauthorized, "Invalid TOTP configuration")
			return
		}
		secret, err := h.Cipher.Decrypt(user.TOTPSecret.String)
		if err != nil {
			h.Logger.Error("failed to decrypt TOTP secret", "user_id", user.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		step, valid := ValidateTOTPCodeWithStep(secret, strings.TrimSpace(req.Code))
		if !valid {
			if recErr := h.Store.RecordFailedTempLogin(r.Context(), req.TempToken, maxOTPAttempts); errors.Is(recErr, store.ErrOTPMaxAttempts) {
				writeError(w, http.StatusTooManyRequests, "Too many invalid MFA attempts; please login again")
				return
			}
			writeError(w, http.StatusUnauthorized, "Invalid TOTP code")
			return
		}
		used, err := h.Store.CheckAndMarkTOTPUsed(r.Context(), user.ID, step)
		if err != nil {
			h.Logger.Error("failed to check TOTP replay protection", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		if used {
			writeError(w, http.StatusUnauthorized, "TOTP code has already been used")
			return
		}
	case "email":
		if req.Code == "" {
			writeError(w, http.StatusUnauthorized, "Missing email verification code")
			return
		}
		if tempData.EmailCode == "" {
			writeError(w, http.StatusBadRequest, "Email verification code not generated. Please select the email MFA method first.")
			return
		}
		if subtle.ConstantTimeCompare([]byte(tempData.EmailCode), []byte(strings.TrimSpace(req.Code))) != 1 {
			if recErr := h.Store.RecordFailedTempLogin(r.Context(), req.TempToken, maxOTPAttempts); errors.Is(recErr, store.ErrOTPMaxAttempts) {
				writeError(w, http.StatusTooManyRequests, "Too many invalid MFA attempts; please login again")
				return
			}
			writeError(w, http.StatusUnauthorized, "Invalid email verification code")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "Unsupported MFA verification method")
		return
	}

	_ = h.Store.DeleteTempLogin(r.Context(), req.TempToken)

	sessionID, err := generateSecureToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if err := h.Store.SaveSession(r.Context(), sessionID, user.ID, user.Email, sessionTTL); err != nil {
		h.Logger.Error("failed to save session", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.setSessionCookie(w, sessionID)
	h.publishEvent(r, user.Email, "login", nil)
	writeJSON(w, http.StatusOK, dto.LoginResponse{
		Message: "Login successful",
		UserID:  user.ID,
	})
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("session_id")
	if err == nil && cookie.Value != "" {
		_ = h.Store.DeleteSession(r.Context(), cookie.Value)
	}
	h.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Logged out successfully"})
}

func (h *AuthHandler) Status(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	user, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, dto.StatusResponse{
		UserID:          user.ID,
		Email:           user.Email,
		Role:            user.Role,
		TOTPEnabled:     user.TOTPEnabled,
		EmailMFAEnabled: user.EmailMFAEnabled,
		Name:            user.Name,
		AvatarURL:       user.AvatarURL,
	})
}
