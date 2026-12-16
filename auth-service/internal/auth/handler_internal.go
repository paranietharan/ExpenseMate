package auth

import (
	"crypto/subtle"
	"errors"
	"net/http"

	"auth-service/internal/repository"
)

func (h *AuthHandler) ResolveUserByEmail(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Internal-Token")
	if h.InternalAPIToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(h.InternalAPIToken)) != 1 {
		writeError(w, http.StatusUnauthorized, "Unauthorized internal request")
		return
	}

	email := normalizeEmail(r.URL.Query().Get("email"))
	if email == "" {
		writeError(w, http.StatusBadRequest, "Email query parameter is required")
		return
	}

	user, err := h.UserRepo.GetVerifiedUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Verified user not found")
			return
		}
		h.Logger.Error("internal user resolve failed", "error", err)
		writeError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, user)
}
