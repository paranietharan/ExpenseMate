package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"expense-service/internal/authclient"
	"expense-service/internal/dto"
	"expense-service/internal/repository"
	"expense-service/internal/service"
)

type mockRepo struct {
	mu       sync.Mutex
	expenses map[string]dto.ExpenseResponse
	settings map[string]bool
	byEmail  map[string]bool
}

func newMockRepo() *mockRepo {
	return &mockRepo{
		expenses: map[string]dto.ExpenseResponse{
			"exp-1": {
				ID:          "exp-1",
				Description: "Old",
				AmountCents: 1000,
				PayerID:     "uid-1",
				PayerEmail:  "alice@example.com",
				CreatorID:   "uid-1",
				Splits: []dto.ExpenseSplit{
					{UserID: "uid-1", UserEmail: "alice@example.com", AmountCents: 500},
					{UserID: "uid-2", UserEmail: "bob@example.com", AmountCents: 500},
				},
			},
		},
		settings: map[string]bool{"uid-1": true, "uid-2": false},
		byEmail:  map[string]bool{"alice@example.com": true, "bob@example.com": false},
	}
}

func (m *mockRepo) Ping(_ context.Context) error { return nil }
func (m *mockRepo) CreateExpense(_ context.Context, exp dto.ExpenseResponse, _ string) (*dto.ExpenseResponse, *repository.IdempotencyResult, error) {
	exp.ID = "exp-new"
	exp.CreatedAt = time.Now()
	return &exp, nil, nil
}
func (m *mockRepo) GetExpenseByID(_ context.Context, id string) (*dto.ExpenseResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.expenses[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &e, nil
}
func (m *mockRepo) ListExpenses(_ context.Context, _ string, _, _ int) ([]dto.ExpenseResponse, bool, error) {
	return []dto.ExpenseResponse{}, false, nil
}
func (m *mockRepo) UpdateExpense(_ context.Context, id, callerID string, exp dto.ExpenseResponse) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.expenses[id]
	if !ok {
		return repository.ErrNotFound
	}
	if cur.PayerID != callerID && cur.CreatorID != callerID {
		return repository.ErrForbidden
	}
	m.expenses[id] = exp
	return nil
}
func (m *mockRepo) DeleteExpense(_ context.Context, id, callerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.expenses[id]
	if !ok {
		return repository.ErrNotFound
	}
	if cur.PayerID != callerID && cur.CreatorID != callerID {
		return repository.ErrForbidden
	}
	delete(m.expenses, id)
	return nil
}
func (m *mockRepo) GetBalances(_ context.Context, _ string) ([]dto.DebtBalance, error) {
	return []dto.DebtBalance{}, nil
}
func (m *mockRepo) GetBalanceWithUser(_ context.Context, _, _ string) (int64, error) {
	return 0, nil
}
func (m *mockRepo) CreateSettlement(_ context.Context, s dto.SettlementResponse, _ string) (*dto.SettlementResponse, *repository.IdempotencyResult, error) {
	return &s, nil, nil
}
func (m *mockRepo) ListSettlements(_ context.Context, _ string, _, _ int) ([]dto.SettlementResponse, bool, error) {
	return []dto.SettlementResponse{}, false, nil
}
func (m *mockRepo) GetSettingsByUserID(_ context.Context, userID string) (bool, error) {
	if v, ok := m.settings[userID]; ok {
		return v, nil
	}
	return true, nil
}
func (m *mockRepo) GetSettingsByEmail(_ context.Context, email string) (bool, error) {
	if v, ok := m.byEmail[email]; ok {
		return v, nil
	}
	return true, nil
}
func (m *mockRepo) UpsertSettings(_ context.Context, userID, email string, enabled bool) error {
	m.settings[userID] = enabled
	m.byEmail[email] = enabled
	return nil
}

type mockResolver struct{}

func (mockResolver) ResolveByEmail(_ context.Context, email, _ string) (string, string, error) {
	switch email {
	case "alice@example.com":
		return "uid-1", "alice@example.com", nil
	case "bob@example.com":
		return "uid-2", "bob@example.com", nil
	default:
		return "", "", authclient.ErrUserNotFound
	}
}

func TestExpenseRoutesPutDeleteAndSettingsAuth(t *testing.T) {
	repo := newMockRepo()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := service.NewExpenseService(repo, mockResolver{}, nil, logger)
	h := NewExpenseHandler(svc, "internal-secret", logger)
	router := h.Routes()

	// 1. PUT /expenses/{id} must route and succeed (was 404 previously!)
	body, _ := json.Marshal(dto.CreateExpenseRequest{
		Description: "Updated",
		AmountCents: 2000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 1000},
			{UserEmail: "bob@example.com", AmountCents: 1000},
		},
	})
	reqPut := httptest.NewRequest(http.MethodPut, "/expenses/exp-1", bytes.NewReader(body))
	reqPut.Header.Set("X-User-ID", "uid-1")
	reqPut.Header.Set("X-User-Email", "alice@example.com")
	recPut := httptest.NewRecorder()
	router.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /expenses/exp-1 expected 200, got %d (%s)", recPut.Code, recPut.Body.String())
	}

	// 2. DELETE /expenses/{id} by non-owner -> 403, by owner -> 200
	reqDelForbidden := httptest.NewRequest(http.MethodDelete, "/expenses/exp-1", nil)
	reqDelForbidden.Header.Set("X-User-ID", "uid-2")
	reqDelForbidden.Header.Set("X-User-Email", "bob@example.com")
	recDelForbidden := httptest.NewRecorder()
	router.ServeHTTP(recDelForbidden, reqDelForbidden)
	if recDelForbidden.Code != http.StatusForbidden {
		t.Fatalf("DELETE by non-owner expected 403, got %d", recDelForbidden.Code)
	}

	reqDel := httptest.NewRequest(http.MethodDelete, "/expenses/exp-1", nil)
	reqDel.Header.Set("X-User-ID", "uid-1")
	reqDel.Header.Set("X-User-Email", "alice@example.com")
	recDel := httptest.NewRecorder()
	router.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /expenses/exp-1 expected 200, got %d", recDel.Code)
	}

	// 3. Public GET /settings must ignore ?email=victim and return caller's settings (uid-1 => true, not bob's false)
	reqSet := httptest.NewRequest(http.MethodGet, "/settings?email=bob@example.com", nil)
	reqSet.Header.Set("X-User-ID", "uid-1")
	reqSet.Header.Set("X-User-Email", "alice@example.com")
	recSet := httptest.NewRecorder()
	router.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("GET /settings expected 200, got %d", recSet.Code)
	}
	var setResp dto.SettingsResponse
	_ = json.Unmarshal(recSet.Body.Bytes(), &setResp)
	if !setResp.NotificationsEnabled {
		t.Fatalf("IDOR vulnerability: GET /settings leaked bob's setting instead of alice's")
	}

	// 4. GET /internal/settings requires X-Internal-Token
	reqIntNoAuth := httptest.NewRequest(http.MethodGet, "/internal/settings?email=bob@example.com", nil)
	recIntNoAuth := httptest.NewRecorder()
	router.ServeHTTP(recIntNoAuth, reqIntNoAuth)
	if recIntNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without internal token, got %d", recIntNoAuth.Code)
	}

	reqIntAuth := httptest.NewRequest(http.MethodGet, "/internal/settings?email=bob@example.com", nil)
	reqIntAuth.Header.Set("X-Internal-Token", "internal-secret")
	recIntAuth := httptest.NewRecorder()
	router.ServeHTTP(recIntAuth, reqIntAuth)
	if recIntAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid internal token, got %d", recIntAuth.Code)
	}
	var intResp dto.SettingsResponse
	_ = json.Unmarshal(recIntAuth.Body.Bytes(), &intResp)
	if intResp.NotificationsEnabled {
		t.Fatalf("expected bob notifications_enabled=false via /internal/settings")
	}
}
