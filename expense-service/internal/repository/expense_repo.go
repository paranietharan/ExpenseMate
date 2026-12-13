package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"expense-service/internal/dto"

	"github.com/lib/pq"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrForbidden    = errors.New("forbidden")
	ErrInvalidInput = errors.New("invalid input")
	ErrConflict     = errors.New("conflict")
)

type IdempotencyResult struct {
	Replayed     bool
	StatusCode   int
	ResponseBody []byte
}

type ExpenseRepository interface {
	CreateExpense(ctx context.Context, exp dto.ExpenseResponse, idempotencyKey string) (*dto.ExpenseResponse, *IdempotencyResult, error)
	GetExpenseByID(ctx context.Context, expenseID string) (*dto.ExpenseResponse, error)
	ListExpenses(ctx context.Context, userID string, limit, offset int) ([]dto.ExpenseResponse, bool, error)
	UpdateExpense(ctx context.Context, expenseID, callerID string, exp dto.ExpenseResponse) error
	DeleteExpense(ctx context.Context, expenseID, callerID string) error
	GetBalances(ctx context.Context, userID string) ([]dto.DebtBalance, error)
	GetBalanceWithUser(ctx context.Context, userID, counterpartyID string) (int64, error)
	CreateSettlement(ctx context.Context, settlement dto.SettlementResponse, idempotencyKey string) (*dto.SettlementResponse, *IdempotencyResult, error)
	ListSettlements(ctx context.Context, userID string, limit, offset int) ([]dto.SettlementResponse, bool, error)
	GetSettingsByUserID(ctx context.Context, userID string) (bool, error)
	GetSettingsByEmail(ctx context.Context, email string) (bool, error)
	UpsertSettings(ctx context.Context, userID, email string, enabled bool) error
	Ping(ctx context.Context) error
}

type PostgresExpenseRepo struct {
	db *sql.DB
}

func NewPostgresExpenseRepo(db *sql.DB) *PostgresExpenseRepo {
	return &PostgresExpenseRepo{db: db}
}

func mapPQError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch string(pqErr.Code) {
		case "23505":
			return ErrConflict
		case "22P02", "23503", "23514":
			return ErrInvalidInput
		}
	}
	return err
}

func (r *PostgresExpenseRepo) Ping(ctx context.Context) error {
	return r.db.PingContext(ctx)
}

func claimOrReplayIdempotency(ctx context.Context, tx *sql.Tx, userID, endpoint, key string) (*IdempotencyResult, error) {
	if key == "" {
		return nil, nil
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO idempotency_keys (user_id, endpoint, idempotency_key, status_code, response_body)
		VALUES ($1, $2, $3, 0, '{}')
		ON CONFLICT (user_id, endpoint, idempotency_key) DO NOTHING
	`, userID, endpoint, key)
	if err != nil {
		return nil, mapPQError(err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		var statusCode int
		var body []byte
		err := tx.QueryRowContext(ctx, `
			SELECT status_code, response_body
			FROM idempotency_keys
			WHERE user_id = $1 AND endpoint = $2 AND idempotency_key = $3
			FOR UPDATE
		`, userID, endpoint, key).Scan(&statusCode, &body)
		if err != nil {
			return nil, mapPQError(err)
		}
		return &IdempotencyResult{
			Replayed:     true,
			StatusCode:   statusCode,
			ResponseBody: body,
		}, nil
	}
	return nil, nil
}

func finalizeIdempotency(ctx context.Context, tx *sql.Tx, userID, endpoint, key string, statusCode int, payload any) error {
	if key == "" {
		return nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE idempotency_keys
		SET status_code = $1, response_body = $2
		WHERE user_id = $3 AND endpoint = $4 AND idempotency_key = $5
	`, statusCode, raw, userID, endpoint, key)
	return mapPQError(err)
}

func (r *PostgresExpenseRepo) CreateExpense(ctx context.Context, exp dto.ExpenseResponse, idempotencyKey string) (*dto.ExpenseResponse, *IdempotencyResult, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	if replay, err := claimOrReplayIdempotency(ctx, tx, exp.CreatorID, "POST /expenses", idempotencyKey); err != nil {
		return nil, nil, err
	} else if replay != nil {
		return nil, replay, nil
	}

	err = tx.QueryRowContext(ctx, `
		INSERT INTO expenses (description, amount_cents, payer_id, payer_email, creator_id, creator_email)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at, updated_at
	`, exp.Description, exp.AmountCents, exp.PayerID, exp.PayerEmail, exp.CreatorID, exp.CreatorEmail).
		Scan(&exp.ID, &exp.CreatedAt, &exp.UpdatedAt)
	if err != nil {
		return nil, nil, mapPQError(err)
	}

	for _, split := range exp.Splits {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO expense_splits (expense_id, user_id, user_email, amount_cents)
			VALUES ($1, $2, $3, $4)
		`, exp.ID, split.UserID, split.UserEmail, split.AmountCents); err != nil {
			return nil, nil, mapPQError(err)
		}
	}

	if err := finalizeIdempotency(ctx, tx, exp.CreatorID, "POST /expenses", idempotencyKey, 201, exp); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &exp, nil, nil
}

func (r *PostgresExpenseRepo) GetExpenseByID(ctx context.Context, expenseID string) (*dto.ExpenseResponse, error) {
	var e dto.ExpenseResponse
	err := r.db.QueryRowContext(ctx, `
		SELECT id, description, amount_cents, payer_id, payer_email, creator_id, creator_email, created_at, updated_at
		FROM expenses
		WHERE id = $1
	`, expenseID).Scan(
		&e.ID, &e.Description, &e.AmountCents, &e.PayerID, &e.PayerEmail,
		&e.CreatorID, &e.CreatorEmail, &e.CreatedAt, &e.UpdatedAt,
	)
	if err != nil {
		return nil, mapPQError(err)
	}

	splitRows, err := r.db.QueryContext(ctx, `
		SELECT user_id, user_email, amount_cents
		FROM expense_splits
		WHERE expense_id = $1
	`, e.ID)
	if err != nil {
		return nil, mapPQError(err)
	}
	defer splitRows.Close()

	e.Splits = []dto.ExpenseSplit{}
	for splitRows.Next() {
		var s dto.ExpenseSplit
		if err := splitRows.Scan(&s.UserID, &s.UserEmail, &s.AmountCents); err != nil {
			return nil, err
		}
		e.Splits = append(e.Splits, s)
	}
	if err := splitRows.Err(); err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *PostgresExpenseRepo) ListExpenses(ctx context.Context, userID string, limit, offset int) ([]dto.ExpenseResponse, bool, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT e.id, e.description, e.amount_cents, e.payer_id, e.payer_email, e.creator_id, e.creator_email, e.created_at, e.updated_at
		FROM expenses e
		LEFT JOIN expense_splits s ON s.expense_id = e.id
		WHERE e.payer_id = $1 OR s.user_id = $1 OR e.creator_id = $1
		ORDER BY e.created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit+1, offset)
	if err != nil {
		return nil, false, mapPQError(err)
	}
	defer rows.Close()

	expenses := make([]dto.ExpenseResponse, 0)
	expenseIDs := make([]string, 0)
	for rows.Next() {
		var e dto.ExpenseResponse
		if err := rows.Scan(
			&e.ID, &e.Description, &e.AmountCents, &e.PayerID, &e.PayerEmail,
			&e.CreatorID, &e.CreatorEmail, &e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			return nil, false, err
		}
		e.Splits = []dto.ExpenseSplit{}
		expenses = append(expenses, e)
		expenseIDs = append(expenseIDs, e.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasMore := false
	if len(expenses) > limit {
		hasMore = true
		expenses = expenses[:limit]
		expenseIDs = expenseIDs[:limit]
	}

	if len(expenseIDs) == 0 {
		return expenses, false, nil
	}

	// Single batch query eliminates the N+1 query pattern.
	splitRows, err := r.db.QueryContext(ctx, `
		SELECT expense_id, user_id, user_email, amount_cents
		FROM expense_splits
		WHERE expense_id = ANY($1)
	`, pq.Array(expenseIDs))
	if err != nil {
		return nil, false, mapPQError(err)
	}
	defer splitRows.Close()

	splitsByExpense := make(map[string][]dto.ExpenseSplit, len(expenseIDs))
	for splitRows.Next() {
		var expID string
		var s dto.ExpenseSplit
		if err := splitRows.Scan(&expID, &s.UserID, &s.UserEmail, &s.AmountCents); err != nil {
			return nil, false, err
		}
		splitsByExpense[expID] = append(splitsByExpense[expID], s)
	}
	if err := splitRows.Err(); err != nil {
		return nil, false, err
	}

	for i := range expenses {
		if sp, ok := splitsByExpense[expenses[i].ID]; ok {
			expenses[i].Splits = sp
		}
	}

	return expenses, hasMore, nil
}

func (r *PostgresExpenseRepo) UpdateExpense(ctx context.Context, expenseID, callerID string, exp dto.ExpenseResponse) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existingPayerID, existingCreatorID string
	err = tx.QueryRowContext(ctx, `
		SELECT payer_id, creator_id
		FROM expenses
		WHERE id = $1
		FOR UPDATE
	`, expenseID).Scan(&existingPayerID, &existingCreatorID)
	if err != nil {
		return mapPQError(err)
	}

	if existingPayerID != callerID && existingCreatorID != callerID {
		return ErrForbidden
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE expenses
		SET description = $1, amount_cents = $2, payer_id = $3, payer_email = $4, updated_at = NOW()
		WHERE id = $5
	`, exp.Description, exp.AmountCents, exp.PayerID, exp.PayerEmail, expenseID); err != nil {
		return mapPQError(err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM expense_splits WHERE expense_id = $1`, expenseID); err != nil {
		return mapPQError(err)
	}

	for _, split := range exp.Splits {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO expense_splits (expense_id, user_id, user_email, amount_cents)
			VALUES ($1, $2, $3, $4)
		`, expenseID, split.UserID, split.UserEmail, split.AmountCents); err != nil {
			return mapPQError(err)
		}
	}

	return tx.Commit()
}

func (r *PostgresExpenseRepo) DeleteExpense(ctx context.Context, expenseID, callerID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var payerID, creatorID string
	err = tx.QueryRowContext(ctx, `
		SELECT payer_id, creator_id
		FROM expenses
		WHERE id = $1
		FOR UPDATE
	`, expenseID).Scan(&payerID, &creatorID)
	if err != nil {
		return mapPQError(err)
	}

	if payerID != callerID && creatorID != callerID {
		return ErrForbidden
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM expenses WHERE id = $1`, expenseID); err != nil {
		return mapPQError(err)
	}

	return tx.Commit()
}

func (r *PostgresExpenseRepo) GetBalances(ctx context.Context, userID string) ([]dto.DebtBalance, error) {
	rows, err := r.db.QueryContext(ctx, `
		WITH ledger AS (
			-- You paid for someone else's split: they owe you (+)
			SELECT s.user_id AS counterparty_id, s.user_email AS counterparty_email, s.amount_cents AS delta_cents
			FROM expenses e
			JOIN expense_splits s ON s.expense_id = e.id
			WHERE e.payer_id = $1 AND s.user_id <> $1

			UNION ALL

			-- Someone else paid for your split: you owe them (-)
			SELECT e.payer_id AS counterparty_id, e.payer_email AS counterparty_email, -s.amount_cents AS delta_cents
			FROM expenses e
			JOIN expense_splits s ON s.expense_id = e.id
			WHERE e.payer_id <> $1 AND s.user_id = $1

			UNION ALL

			-- You paid a settlement: reduces what you owe / increases credit (+)
			SELECT payee_id AS counterparty_id, payee_email AS counterparty_email, amount_cents AS delta_cents
			FROM settlements
			WHERE payer_id = $1

			UNION ALL

			-- Someone settled with you: reduces what they owe (-)
			SELECT payer_id AS counterparty_id, payer_email AS counterparty_email, -amount_cents AS delta_cents
			FROM settlements
			WHERE payee_id = $1
		)
		SELECT counterparty_id, MAX(counterparty_email) AS email, SUM(delta_cents) AS balance_cents
		FROM ledger
		GROUP BY counterparty_id
		HAVING SUM(delta_cents) <> 0
		ORDER BY MAX(counterparty_email) ASC, counterparty_id ASC
	`, userID)
	if err != nil {
		return nil, mapPQError(err)
	}
	defer rows.Close()

	balances := make([]dto.DebtBalance, 0)
	for rows.Next() {
		var b dto.DebtBalance
		if err := rows.Scan(&b.UserID, &b.UserEmail, &b.BalanceCents); err != nil {
			return nil, err
		}
		balances = append(balances, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return balances, nil
}

func (r *PostgresExpenseRepo) GetBalanceWithUser(ctx context.Context, userID, counterpartyID string) (int64, error) {
	var balance int64
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(delta_cents), 0)
		FROM (
			SELECT s.amount_cents AS delta_cents
			FROM expenses e
			JOIN expense_splits s ON s.expense_id = e.id
			WHERE e.payer_id = $1 AND s.user_id = $2

			UNION ALL

			SELECT -s.amount_cents AS delta_cents
			FROM expenses e
			JOIN expense_splits s ON s.expense_id = e.id
			WHERE e.payer_id = $2 AND s.user_id = $1

			UNION ALL

			SELECT amount_cents AS delta_cents
			FROM settlements
			WHERE payer_id = $1 AND payee_id = $2

			UNION ALL

			SELECT -amount_cents AS delta_cents
			FROM settlements
			WHERE payer_id = $2 AND payee_id = $1
		) sub
	`, userID, counterpartyID).Scan(&balance)
	if err != nil {
		return 0, mapPQError(err)
	}
	return balance, nil
}

func (r *PostgresExpenseRepo) CreateSettlement(ctx context.Context, settlement dto.SettlementResponse, idempotencyKey string) (*dto.SettlementResponse, *IdempotencyResult, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	if replay, err := claimOrReplayIdempotency(ctx, tx, settlement.PayerID, "POST /settlements", idempotencyKey); err != nil {
		return nil, nil, err
	} else if replay != nil {
		return nil, replay, nil
	}

	err = tx.QueryRowContext(ctx, `
		INSERT INTO settlements (payer_id, payer_email, payee_id, payee_email, amount_cents)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at
	`, settlement.PayerID, settlement.PayerEmail, settlement.PayeeID, settlement.PayeeEmail, settlement.AmountCents).
		Scan(&settlement.ID, &settlement.CreatedAt)
	if err != nil {
		return nil, nil, mapPQError(err)
	}

	if err := finalizeIdempotency(ctx, tx, settlement.PayerID, "POST /settlements", idempotencyKey, 201, settlement); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return &settlement, nil, nil
}

func (r *PostgresExpenseRepo) ListSettlements(ctx context.Context, userID string, limit, offset int) ([]dto.SettlementResponse, bool, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, payer_id, payer_email, payee_id, payee_email, amount_cents, created_at
		FROM settlements
		WHERE payer_id = $1 OR payee_id = $1
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, userID, limit+1, offset)
	if err != nil {
		return nil, false, mapPQError(err)
	}
	defer rows.Close()

	settlements := make([]dto.SettlementResponse, 0)
	for rows.Next() {
		var s dto.SettlementResponse
		if err := rows.Scan(&s.ID, &s.PayerID, &s.PayerEmail, &s.PayeeID, &s.PayeeEmail, &s.AmountCents, &s.CreatedAt); err != nil {
			return nil, false, err
		}
		settlements = append(settlements, s)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasMore := false
	if len(settlements) > limit {
		hasMore = true
		settlements = settlements[:limit]
	}
	return settlements, hasMore, nil
}

func (r *PostgresExpenseRepo) GetSettingsByUserID(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx,
		`SELECT notifications_enabled FROM user_settings WHERE user_id = $1`,
		userID,
	).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, mapPQError(err)
	}
	return enabled, nil
}

func (r *PostgresExpenseRepo) GetSettingsByEmail(ctx context.Context, email string) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx,
		`SELECT notifications_enabled FROM user_settings WHERE email = $1`,
		email,
	).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, mapPQError(err)
	}
	return enabled, nil
}

func (r *PostgresExpenseRepo) UpsertSettings(ctx context.Context, userID, email string, enabled bool) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO user_settings (user_id, email, notifications_enabled, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (user_id)
		DO UPDATE SET email = EXCLUDED.email, notifications_enabled = EXCLUDED.notifications_enabled, updated_at = NOW()
	`, userID, email, enabled)
	return mapPQError(err)
}
