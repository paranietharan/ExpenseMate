package auth

import (
	"errors"
	"net/http"

	"auth-service/internal/dto"
	"auth-service/internal/repository"
)

func (h *AuthHandler) SearchFriend(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	email := normalizeEmail(r.URL.Query().Get("email"))
	if email == "" {
		writeError(w, http.StatusBadRequest, "Email query parameter is required")
		return
	}

	target, err := h.UserRepo.GetVerifiedUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	blocked, err := h.SocialRepo.IsBlocked(r.Context(), sess.UserID, target.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if blocked {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}

	writeJSON(w, http.StatusOK, target)
}

func (h *AuthHandler) SendFriendRequest(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.FriendRequestInput
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	req.FriendEmail = normalizeEmail(req.FriendEmail)
	if req.FriendEmail == "" {
		writeError(w, http.StatusBadRequest, "Friend email is required")
		return
	}

	receiver, err := h.UserRepo.GetVerifiedUserByEmail(r.Context(), req.FriendEmail)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if sess.UserID == receiver.UserID {
		writeError(w, http.StatusBadRequest, "You cannot add yourself as a friend")
		return
	}

	blocked, err := h.SocialRepo.IsBlocked(r.Context(), sess.UserID, receiver.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if blocked {
		writeError(w, http.StatusForbidden, "Action blocked")
		return
	}

	friends, err := h.SocialRepo.AreFriends(r.Context(), sess.UserID, receiver.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if friends {
		writeError(w, http.StatusConflict, "You are already friends with this user")
		return
	}

	pending, err := h.SocialRepo.HasPendingFriendRequest(r.Context(), sess.UserID, receiver.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if pending {
		writeError(w, http.StatusConflict, "A pending friend request already exists between you and this user")
		return
	}

	sender, err := h.UserRepo.GetUserByID(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	if err := h.SocialRepo.UpsertFriendRequest(r.Context(), sess.UserID, receiver.UserID); err != nil {
		h.Logger.Error("failed to create friend request", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	h.publishEvent(r, receiver.Email, "friend_request", map[string]string{
		"sender_email": sender.Email,
	})
	writeJSON(w, http.StatusOK, map[string]string{"message": "Friend request sent successfully"})
}

func (h *AuthHandler) AcceptFriendRequest(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.AcceptFriendRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.RequestID == "" {
		writeError(w, http.StatusBadRequest, "Request ID is required")
		return
	}

	err = h.SocialRepo.AcceptFriendRequest(r.Context(), req.RequestID, sess.UserID)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, "Invalid request ID format")
		case errors.Is(err, repository.ErrNotFound):
			writeError(w, http.StatusNotFound, "Friend request not found")
		case errors.Is(err, repository.ErrForbidden):
			writeError(w, http.StatusForbidden, "Unauthorized action")
		case errors.Is(err, repository.ErrAlreadyProcessed):
			writeError(w, http.StatusBadRequest, "Friend request already processed")
		case errors.Is(err, repository.ErrBlocked):
			writeError(w, http.StatusForbidden, "Action blocked")
		default:
			h.Logger.Error("failed to accept friend request", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Friend request accepted successfully"})
}

func (h *AuthHandler) RejectFriendRequest(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.AcceptFriendRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.RequestID == "" {
		writeError(w, http.StatusBadRequest, "Request ID is required")
		return
	}

	err = h.SocialRepo.RejectFriendRequest(r.Context(), req.RequestID, sess.UserID)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, "Invalid request ID format")
		case errors.Is(err, repository.ErrNotFound):
			writeError(w, http.StatusNotFound, "Friend request not found")
		case errors.Is(err, repository.ErrForbidden):
			writeError(w, http.StatusForbidden, "Unauthorized action")
		case errors.Is(err, repository.ErrAlreadyProcessed):
			writeError(w, http.StatusBadRequest, "Friend request already processed")
		default:
			h.Logger.Error("failed to reject friend request", "error", err)
			writeError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Friend request rejected"})
}

func (h *AuthHandler) BlockUser(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.BlockUserRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.UserID == "" {
		writeError(w, http.StatusBadRequest, "User ID is required")
		return
	}
	if req.UserID == sess.UserID {
		writeError(w, http.StatusBadRequest, "You cannot block yourself")
		return
	}

	if err := h.SocialRepo.BlockUser(r.Context(), sess.UserID, req.UserID); err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, "Invalid user ID format")
			return
		}
		h.Logger.Error("failed to block user", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "User blocked successfully"})
}

func (h *AuthHandler) UnblockUser(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.BlockUserRequest
	if err := h.decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.UserID == "" {
		writeError(w, http.StatusBadRequest, "User ID is required")
		return
	}

	if err := h.SocialRepo.UnblockUser(r.Context(), sess.UserID, req.UserID); err != nil {
		if errors.Is(err, repository.ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, "Invalid user ID format")
			return
		}
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "User unblocked successfully"})
}

func (h *AuthHandler) ListFriends(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	friends, err := h.SocialRepo.ListFriends(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, friends)
}

func (h *AuthHandler) ListBlockedUsers(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	blocked, err := h.SocialRepo.ListBlockedUsers(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, blocked)
}

func (h *AuthHandler) ListFriendRequests(w http.ResponseWriter, r *http.Request) {
	sess, err := h.getAuthenticatedUser(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	requests, err := h.SocialRepo.ListFriendRequests(r.Context(), sess.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, requests)
}
