package auth

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"auth-service/internal/dto"
	"auth-service/internal/repository"

	"golang.org/x/crypto/bcrypt"
)

func (h *AuthHandler) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req dto.PasswordResetRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Email = normalizeEmail(req.Email)
	if !isValidEmail(req.Email) {
		writeError(w, http.StatusBadRequest, "Valid email is required")
		return
	}

	_, err := h.UserRepo.GetUserByEmail(r.Context(), req.Email)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]string{"message": "If the email is registered, a password reset code has been sent."})
			return
		}
		h.Logger.Error("failed to lookup user for password reset", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	code, err := generateEmailCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	pendingKey := fmt.Sprintf("password_reset_code:%s", req.Email)
	if err := h.Store.SaveOTP(r.Context(), pendingKey, code, "", otpTTL); err != nil {
		h.Logger.Error("failed to cache password reset code", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if h.PrintMFACodes {
		h.Logger.Info("dev password reset code generated", "email", req.Email, "code", code)
	}
	h.publishEvent(r, req.Email, "forgot_password", map[string]string{"code": code})

	writeJSON(w, http.StatusOK, map[string]string{"message": "If the email is registered, a password reset code has been sent."})
}

func (h *AuthHandler) VerifyPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req dto.PasswordResetVerifyRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Email = normalizeEmail(req.Email)
	req.Code = strings.TrimSpace(req.Code)
	if req.Email == "" || req.Code == "" || len(req.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "Email, code and a password with min 8 characters are required")
		return
	}

	pendingKey := fmt.Sprintf("password_reset_code:%s", req.Email)
	if _, err := h.Store.VerifyOTP(r.Context(), pendingKey, req.Code, maxOTPAttempts); err != nil {
		h.handleOTPError(w, err, "Verification code expired or not found")
		return
	}

	user, err := h.UserRepo.GetUserByEmail(r.Context(), req.Email)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.UserRepo.UpdatePasswordByEmail(r.Context(), req.Email, string(hashedPassword)); err != nil {
		h.Logger.Error("failed to update password during reset", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.Store.RevokeAllUserSessions(r.Context(), user.ID); err != nil {
		h.Logger.Error("failed to revoke user sessions after password reset", "user_id", user.ID, "error", err)
	}

	h.publishEvent(r, req.Email, "change_password", nil)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Password has been reset successfully. You can now login."})
}

func (h *AuthHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.PasswordChangeRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.OldPassword == "" || len(req.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "Old password and new password (min 8 characters) are required")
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

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.OldPassword)); err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid old password")
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.UserRepo.UpdatePasswordByID(r.Context(), sess.UserID, string(hashedPassword)); err != nil {
		h.Logger.Error("failed to change password", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	// Revoke all active sessions (including any stolen tokens) and rotate the caller's session.
	if err := h.Store.RevokeAllUserSessions(r.Context(), sess.UserID); err != nil {
		h.Logger.Error("failed to revoke sessions on password change", "error", err)
	}
	newSessionID, err := generateSecureToken()
	if err == nil {
		if saveErr := h.Store.SaveSession(r.Context(), newSessionID, user.ID, user.Email, sessionTTL); saveErr == nil {
			h.setSessionCookie(w, newSessionID)
		}
	}

	h.publishEvent(r, user.Email, "change_password", nil)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Password changed successfully"})
}

func (h *AuthHandler) ChangeName(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.ChangeNameRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 255 {
		writeError(w, http.StatusBadRequest, "Name must be between 1 and 255 characters")
		return
	}

	if err := h.UserRepo.UpdateName(r.Context(), sess.UserID, req.Name); err != nil {
		h.Logger.Error("failed to update name", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Name changed successfully"})
}

func (h *AuthHandler) ChangeAvatar(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.ChangeAvatarRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.AvatarURL = strings.TrimSpace(req.AvatarURL)
	if req.AvatarURL != "" {
		if len(req.AvatarURL) > 1024 {
			writeError(w, http.StatusBadRequest, "Avatar URL exceeds maximum length")
			return
		}
		parsed, err := url.ParseRequestURI(req.AvatarURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			writeError(w, http.StatusBadRequest, "Avatar URL must be a valid http or https URL")
			return
		}
	}

	if err := h.UserRepo.UpdateAvatar(r.Context(), sess.UserID, req.AvatarURL); err != nil {
		h.Logger.Error("failed to update avatar", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Avatar updated successfully"})
}

func (h *AuthHandler) RequestEmailChange(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.RequestEmailChangeRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.NewEmail = normalizeEmail(req.NewEmail)
	if !isValidEmail(req.NewEmail) {
		writeError(w, http.StatusBadRequest, "Valid new email is required")
		return
	}

	exists, err := h.UserRepo.EmailExists(r.Context(), req.NewEmail)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if exists {
		writeError(w, http.StatusConflict, "Email is already taken")
		return
	}

	code, err := generateEmailCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	pendingKey := fmt.Sprintf("pending_email_change:%s", sess.UserID)
	if err := h.Store.SaveOTP(r.Context(), pendingKey, code, req.NewEmail, otpTTL); err != nil {
		h.Logger.Error("failed to save pending email change", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if h.PrintMFACodes {
		h.Logger.Info("dev email change OTP generated", "new_email", req.NewEmail, "code", code)
	}
	h.publishEvent(r, req.NewEmail, "email_change", map[string]string{"code": code})

	writeJSON(w, http.StatusOK, map[string]string{"message": "Verification code sent to your new email."})
}

func (h *AuthHandler) VerifyEmailChange(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.VerifyEmailChangeRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.Code = strings.TrimSpace(req.Code)
	if req.Code == "" {
		writeError(w, http.StatusBadRequest, "Verification code is required")
		return
	}

	pendingKey := fmt.Sprintf("pending_email_change:%s", sess.UserID)
	newEmail, err := h.Store.VerifyOTP(r.Context(), pendingKey, req.Code, maxOTPAttempts)
	if err != nil {
		h.handleOTPError(w, err, "Verification code expired or email change not requested")
		return
	}
	if newEmail == "" {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.UserRepo.UpdateEmail(r.Context(), sess.UserID, newEmail); err != nil {
		if errors.Is(err, repository.ErrConflict) {
			writeError(w, http.StatusConflict, "Email is already taken")
			return
		}
		h.Logger.Error("failed to update user email", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.Store.UpdateUserSessionsEmail(r.Context(), sess.UserID, newEmail); err != nil {
		h.Logger.Error("failed to propagate updated email to active sessions", "user_id", sess.UserID, "error", err)
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Email updated successfully"})
}
