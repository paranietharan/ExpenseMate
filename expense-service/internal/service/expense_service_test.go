package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"expense-service/internal/authclient"
	"expense-service/internal/dto"
	"expense-service/internal/repository"
)

type fakeResolver struct {
	users map[string]string // email -> userID
}

func (r *fakeResolver) ResolveByEmail(_ context.Context, email, _ string) (string, string, error) {
	id, ok := r.users[email]
	if !ok {
		return "", "", authclient.ErrUserNotFound
	}
	return id, email, nil
}

type fakePublisher struct {
	mu     sync.Mutex
	events []struct {
		RoutingKey string
		Email      string
		EventType  string
		Metadata   map[string]string
	}
}

func (p *fakePublisher) PublishNotification(_ context.Context, routingKey, email, eventType string, metadata map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, struct {
		RoutingKey string
		Email      string
		EventType  string
		Metadata   map[string]string
	}{RoutingKey: routingKey, Email: email, EventType: eventType, Metadata: metadata})
	return nil
}

func (p *fakePublisher) Close(_ context.Context) error { return nil }

type fakeExpenseRepo struct {
	mu           sync.Mutex
	expenses     map[string]dto.ExpenseResponse
	settlements  map[string]dto.SettlementResponse
	idempotency  map[string]repository.IdempotencyResult
	settingsByID map[string]struct {
		Email   string
		Enabled bool
	}
	balanceWith map[string]int64
	seq         int
}

func newFakeExpenseRepo() *fakeExpenseRepo {
	return &fakeExpenseRepo{
		expenses:    make(map[string]dto.ExpenseResponse),
		settlements: make(map[string]dto.SettlementResponse),
		idempotency: make(map[string]repository.IdempotencyResult),
		settingsByID: make(map[string]struct {
			Email   string
			Enabled bool
		}),
		balanceWith: make(map[string]int64),
	}
}

func (r *fakeExpenseRepo) Ping(_ context.Context) error { return nil }

func (r *fakeExpenseRepo) CreateExpense(_ context.Context, exp dto.ExpenseResponse, idempotencyKey string) (*dto.ExpenseResponse, *repository.IdempotencyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if idempotencyKey != "" {
		k := exp.CreatorID + ":POST /expenses:" + idempotencyKey
		if cached, ok := r.idempotency[k]; ok {
			cp := cached
			return nil, &cp, nil
		}
	}
	r.seq++
	exp.ID = "exp-" + string(rune('0'+r.seq))
	exp.CreatedAt = time.Now()
	exp.UpdatedAt = exp.CreatedAt
	r.expenses[exp.ID] = exp
	if idempotencyKey != "" {
		raw, _ := json.Marshal(exp)
		r.idempotency[exp.CreatorID+":POST /expenses:"+idempotencyKey] = repository.IdempotencyResult{
			Replayed:     true,
			StatusCode:   201,
			ResponseBody: raw,
		}
	}
	return &exp, nil, nil
}

func (r *fakeExpenseRepo) GetExpenseByID(_ context.Context, expenseID string) (*dto.ExpenseResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.expenses[expenseID]
	if !ok {
		return nil, repository.ErrNotFound
	}
	return &e, nil
}

func (r *fakeExpenseRepo) ListExpenses(_ context.Context, _ string, _, _ int) ([]dto.ExpenseResponse, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]dto.ExpenseResponse, 0, len(r.expenses))
	for _, e := range r.expenses {
		out = append(out, e)
	}
	return out, false, nil
}

func (r *fakeExpenseRepo) UpdateExpense(_ context.Context, expenseID, callerID string, exp dto.ExpenseResponse) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.expenses[expenseID]
	if !ok {
		return repository.ErrNotFound
	}
	if cur.PayerID != callerID && cur.CreatorID != callerID {
		return repository.ErrForbidden
	}
	exp.ID = expenseID
	exp.CreatorID = cur.CreatorID
	exp.CreatorEmail = cur.CreatorEmail
	r.expenses[expenseID] = exp
	return nil
}

func (r *fakeExpenseRepo) DeleteExpense(_ context.Context, expenseID, callerID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.expenses[expenseID]
	if !ok {
		return repository.ErrNotFound
	}
	if cur.PayerID != callerID && cur.CreatorID != callerID {
		return repository.ErrForbidden
	}
	delete(r.expenses, expenseID)
	return nil
}

func (r *fakeExpenseRepo) GetBalances(_ context.Context, _ string) ([]dto.DebtBalance, error) {
	return []dto.DebtBalance{}, nil
}

func (r *fakeExpenseRepo) GetBalanceWithUser(_ context.Context, userID, counterpartyID string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.balanceWith[userID+":"+counterpartyID], nil
}

func (r *fakeExpenseRepo) CreateSettlement(_ context.Context, s dto.SettlementResponse, idempotencyKey string) (*dto.SettlementResponse, *repository.IdempotencyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if idempotencyKey != "" {
		k := s.PayerID + ":POST /settlements:" + idempotencyKey
		if cached, ok := r.idempotency[k]; ok {
			cp := cached
			return nil, &cp, nil
		}
	}
	r.seq++
	s.ID = "set-" + string(rune('0'+r.seq))
	s.CreatedAt = time.Now()
	r.settlements[s.ID] = s
	if idempotencyKey != "" {
		raw, _ := json.Marshal(s)
		r.idempotency[s.PayerID+":POST /settlements:"+idempotencyKey] = repository.IdempotencyResult{
			Replayed:     true,
			StatusCode:   201,
			ResponseBody: raw,
		}
	}
	return &s, nil, nil
}

func (r *fakeExpenseRepo) ListSettlements(_ context.Context, _ string, _, _ int) ([]dto.SettlementResponse, bool, error) {
	return []dto.SettlementResponse{}, false, nil
}

func (r *fakeExpenseRepo) GetSettingsByUserID(_ context.Context, userID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.settingsByID[userID]; ok {
		return s.Enabled, nil
	}
	return true, nil
}

func (r *fakeExpenseRepo) GetSettingsByEmail(_ context.Context, email string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.settingsByID {
		if s.Email == email {
			return s.Enabled, nil
		}
	}
	return true, nil
}

func (r *fakeExpenseRepo) UpsertSettings(_ context.Context, userID, email string, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settingsByID[userID] = struct {
		Email   string
		Enabled bool
	}{Email: email, Enabled: enabled}
	return nil
}

func TestExpenseServiceValidationAndIdempotency(t *testing.T) {
	repo := newFakeExpenseRepo()
	resolver := &fakeResolver{users: map[string]string{
		"alice@example.com": "uid-alice",
		"bob@example.com":   "uid-bob",
	}}
	pub := &fakePublisher{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewExpenseService(repo, resolver, pub, logger)
	ctx := context.Background()

	// 1. Sum mismatch rejected
	if _, _, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "", "req-1", dto.CreateExpenseRequest{
		Description: "Dinner",
		AmountCents: 1000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 500},
			{UserEmail: "bob@example.com", AmountCents: 400},
		},
	}); err == nil {
		t.Fatalf("expected sum mismatch validation error")
	}

	// 2. Negative split rejected
	if _, _, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "", "req-1", dto.CreateExpenseRequest{
		Description: "Dinner",
		AmountCents: 1000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 1500},
			{UserEmail: "bob@example.com", AmountCents: -500},
		},
	}); err == nil {
		t.Fatalf("expected negative split validation error")
	}

	// 3. Duplicate participant rejected
	if _, _, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "", "req-1", dto.CreateExpenseRequest{
		Description: "Dinner",
		AmountCents: 1000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 500},
			{UserEmail: "alice@example.com", AmountCents: 500},
		},
	}); err == nil {
		t.Fatalf("expected duplicate participant validation error")
	}

	// 4. Unknown participant rejected (no synthetic UUID created)
	if _, _, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "", "req-1", dto.CreateExpenseRequest{
		Description: "Dinner",
		AmountCents: 1000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 500},
			{UserEmail: "stranger@example.com", AmountCents: 500},
		},
	}); err == nil {
		t.Fatalf("expected error for unregistered participant")
	}

	// 5. Valid creation + idempotency replay
	validReq := dto.CreateExpenseRequest{
		Description: "Dinner",
		AmountCents: 1000,
		Splits: []dto.ExpenseSplit{
			{UserEmail: "alice@example.com", AmountCents: 500},
			{UserEmail: "bob@example.com", AmountCents: 500},
		},
	}
	created, replay, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "idem-1", "req-42", validReq)
	if err != nil || created == nil || replay != nil {
		t.Fatalf("expected created expense, got created=%v replay=%v err=%v", created, replay, err)
	}
	if len(pub.events) != 1 || pub.events[0].Metadata["amount"] != "10.00" || pub.events[0].Metadata["request_id"] != "req-42" {
		t.Errorf("unexpected published event: %+v", pub.events)
	}

	// Replay with same Idempotency-Key must not create duplicate or re-publish notification
	created2, replay2, err := svc.CreateExpense(ctx, "uid-alice", "alice@example.com", "idem-1", "req-43", validReq)
	if err != nil || created2 != nil || replay2 == nil || !replay2.Replayed {
		t.Fatalf("expected idempotent replay, got created=%v replay=%v err=%v", created2, replay2, err)
	}
	if len(repo.expenses) != 1 || len(pub.events) != 1 {
		t.Errorf("expected exactly 1 expense and 1 notification after replay, got expenses=%d events=%d", len(repo.expenses), len(pub.events))
	}
}

func TestSettlementValidationAndSettingsEmail(t *testing.T) {
	repo := newFakeExpenseRepo()
	resolver := &fakeResolver{users: map[string]string{
		"alice@example.com": "uid-alice",
		"bob@example.com":   "uid-bob",
	}}
	pub := &fakePublisher{}
	svc := NewExpenseService(repo, resolver, pub, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()

	// Self-settlement rejected
	if _, _, err := svc.SettleDebt(ctx, "uid-bob", "bob@example.com", "", "r1", dto.SettlementRequest{
		PayeeID: "uid-bob", PayeeEmail: "bob@example.com", AmountCents: 100,
	}); err == nil {
		t.Fatalf("expected self-settlement rejection")
	}

	// No debt owed -> rejected
	if _, _, err := svc.SettleDebt(ctx, "uid-bob", "bob@example.com", "", "r1", dto.SettlementRequest{
		PayeeID: "uid-alice", PayeeEmail: "alice@example.com", AmountCents: 100,
	}); err == nil {
		t.Fatalf("expected rejection when no debt owed")
	}

	// Bob owes Alice 500 cents (-500)
	repo.balanceWith["uid-bob:uid-alice"] = -500

	// Overpayment rejected
	if _, _, err := svc.SettleDebt(ctx, "uid-bob", "bob@example.com", "", "r1", dto.SettlementRequest{
		PayeeID: "uid-alice", PayeeEmail: "alice@example.com", AmountCents: 600,
	}); err == nil {
		t.Fatalf("expected overpayment rejection")
	}

	// Valid settlement succeeds
	set, _, err := svc.SettleDebt(ctx, "uid-bob", "bob@example.com", "set-1", "r2", dto.SettlementRequest{
		PayeeEmail: "alice@example.com", AmountCents: 500,
	})
	if err != nil || set == nil || set.PayeeID != "uid-alice" {
		t.Fatalf("expected settlement success, got set=%v err=%v", set, err)
	}

	// UpdateSettings stores real user email (not unknown@example.com)
	if err := svc.UpdateSettings(ctx, "uid-bob", "BOB@example.com", false); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	enabled, err := svc.GetSettingsByEmail(ctx, "bob@example.com")
	if err != nil || enabled {
		t.Fatalf("expected notifications disabled for bob@example.com, got enabled=%v err=%v", enabled, err)
	}
}
