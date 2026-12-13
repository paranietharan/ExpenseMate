package handler

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"expense-service/internal/dto"
	"expense-service/internal/repository"
	"expense-service/internal/service"
)

const (
	maxBodyBytes = 1 << 20 // 1 MiB
	defaultLimit = 20
	maxLimit     = 100
)

type ExpenseHandler struct {
	svc              *service.ExpenseService
	internalAPIToken string
	logger           *slog.Logger
}

func NewExpenseHandler(svc *service.ExpenseService, internalAPIToken string, logger *slog.Logger) *ExpenseHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &ExpenseHandler{
		svc:              svc,
		internalAPIToken: internalAPIToken,
		logger:           logger,
	}
}

func (h *ExpenseHandler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /expenses", h.CreateExpense)
	mux.HandleFunc("GET /expenses", h.ListExpenses)
	mux.HandleFunc("PUT /expenses/{id}", h.UpdateExpense)
	mux.HandleFunc("DELETE /expenses/{id}", h.DeleteExpense)

	mux.HandleFunc("POST /settlements", h.SettleDebt)
	mux.HandleFunc("GET /settlements", h.ListSettlements)
	mux.HandleFunc("GET /balances", h.GetBalances)

	mux.HandleFunc("GET /settings", h.GetSettings)
	mux.HandleFunc("PUT /settings", h.UpdateSettings)
	mux.HandleFunc("GET /internal/settings", h.GetInternalSettings)

	mux.HandleFunc("GET /health", h.Health)
	return mux
}

func getUserInfo(r *http.Request) (string, string, error) {
	userID := strings.TrimSpace(r.Header.Get("X-User-ID"))
	userEmail := strings.TrimSpace(strings.ToLower(r.Header.Get("X-User-Email")))
	if userID == "" {
		return "", "", errors.New("unauthorized: X-User-ID header missing")
	}
	if userEmail == "" {
		return "", "", errors.New("unauthorized: X-User-Email header missing")
	}
	return userID, userEmail, nil
}

func parsePagination(r *http.Request) (int, int, error) {
	limit := defaultLimit
	offset := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return 0, 0, errors.New("limit must be a positive integer")
		}
		if v > maxLimit {
			v = maxLimit
		}
		limit = v
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("offset")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return 0, 0, errors.New("offset must be a non-negative integer")
		}
		offset = v
	}
	return limit, offset, nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	return json.NewDecoder(r.Body).Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (h *ExpenseHandler) handleServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, service.ErrValidation), errors.Is(err, repository.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, repository.ErrNotFound):
		writeError(w, http.StatusNotFound, "Resource not found")
	case errors.Is(err, repository.ErrForbidden):
		writeError(w, http.StatusForbidden, "Only the payer or creator can modify this expense")
	case errors.Is(err, service.ErrParticipant):
		h.logger.Error("upstream auth lookup failed", "error", err, "request_id", r.Header.Get("X-Request-ID"))
		writeError(w, http.StatusBadGateway, "Unable to verify participants with auth service")
	default:
		h.logger.Error("unexpected expense service error", "error", err, "request_id", r.Header.Get("X-Request-ID"))
		writeError(w, http.StatusInternalServerError, "Internal server error")
	}
}

func (h *ExpenseHandler) CreateExpense(w http.ResponseWriter, r *http.Request) {
	userID, userEmail, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.CreateExpenseRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idempotencyKey) > 128 {
		writeError(w, http.StatusBadRequest, "Idempotency-Key exceeds maximum length")
		return
	}

	created, replay, err := h.svc.CreateExpense(r.Context(), userID, userEmail, idempotencyKey, r.Header.Get("X-Request-ID"), req)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	if replay != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Idempotent-Replay", "true")
		w.WriteHeader(replay.StatusCode)
		_, _ = w.Write(replay.ResponseBody)
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

func (h *ExpenseHandler) ListExpenses(w http.ResponseWriter, r *http.Request) {
	userID, _, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	limit, offset, err := parsePagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	res, err := h.svc.ListExpenses(r.Context(), userID, limit, offset)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *ExpenseHandler) UpdateExpense(w http.ResponseWriter, r *http.Request) {
	userID, userEmail, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	expenseID := r.PathValue("id")
	if expenseID == "" {
		expenseID = strings.TrimPrefix(r.URL.Path, "/expenses/")
	}

	var req dto.CreateExpenseRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := h.svc.UpdateExpense(r.Context(), expenseID, userID, userEmail, r.Header.Get("X-Request-ID"), req); err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Expense updated successfully"})
}

func (h *ExpenseHandler) DeleteExpense(w http.ResponseWriter, r *http.Request) {
	userID, _, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	expenseID := r.PathValue("id")
	if expenseID == "" {
		expenseID = strings.TrimPrefix(r.URL.Path, "/expenses/")
	}

	if err := h.svc.DeleteExpense(r.Context(), expenseID, userID); err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Expense deleted successfully"})
}

func (h *ExpenseHandler) GetBalances(w http.ResponseWriter, r *http.Request) {
	userID, _, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	balances, err := h.svc.GetBalances(r.Context(), userID)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, balances)
}

func (h *ExpenseHandler) SettleDebt(w http.ResponseWriter, r *http.Request) {
	userID, userEmail, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.SettlementRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idempotencyKey) > 128 {
		writeError(w, http.StatusBadRequest, "Idempotency-Key exceeds maximum length")
		return
	}

	created, replay, err := h.svc.SettleDebt(r.Context(), userID, userEmail, idempotencyKey, r.Header.Get("X-Request-ID"), req)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	if replay != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Idempotent-Replay", "true")
		w.WriteHeader(replay.StatusCode)
		_, _ = w.Write(replay.ResponseBody)
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

func (h *ExpenseHandler) ListSettlements(w http.ResponseWriter, r *http.Request) {
	userID, _, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	limit, offset, err := parsePagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	res, err := h.svc.ListSettlements(r.Context(), userID, limit, offset)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *ExpenseHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	userID, _, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	enabled, err := h.svc.GetSettingsByUserID(r.Context(), userID)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dto.SettingsResponse{NotificationsEnabled: enabled})
}

func (h *ExpenseHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	userID, userEmail, err := getUserInfo(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}

	var req dto.UpdateSettingsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if err := h.svc.UpdateSettings(r.Context(), userID, userEmail, req.NotificationsEnabled); err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Settings updated successfully"})
}

func (h *ExpenseHandler) GetInternalSettings(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Internal-Token")
	if h.internalAPIToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(h.internalAPIToken)) != 1 {
		writeError(w, http.StatusUnauthorized, "Unauthorized internal request")
		return
	}

	email := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("email")))
	if email == "" {
		writeError(w, http.StatusBadRequest, "Email query parameter is required")
		return
	}

	enabled, err := h.svc.GetSettingsByEmail(r.Context(), email)
	if err != nil {
		h.handleServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dto.SettingsResponse{NotificationsEnabled: enabled})
}

func (h *ExpenseHandler) Health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := h.svc.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "DOWN", "postgres": "DOWN"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "UP", "postgres": "OK"})
}
