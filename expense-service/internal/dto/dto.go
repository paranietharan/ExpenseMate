package dto

import "time"

type ExpenseSplit struct {
	UserID      string `json:"user_id"`
	UserEmail   string `json:"user_email"`
	AmountCents int64  `json:"amount_cents"`
}

type CreateExpenseRequest struct {
	PayerEmail  *string        `json:"payer_email,omitempty"`
	Description string         `json:"description"`
	AmountCents int64          `json:"amount_cents"`
	Splits      []ExpenseSplit `json:"splits"`
}

type ExpenseResponse struct {
	ID           string         `json:"id"`
	Description  string         `json:"description"`
	AmountCents  int64          `json:"amount_cents"`
	PayerID      string         `json:"payer_id"`
	PayerEmail   string         `json:"payer_email"`
	CreatorID    string         `json:"creator_id"`
	CreatorEmail string         `json:"creator_email"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	Splits       []ExpenseSplit `json:"splits"`
}

type PaginatedExpensesResponse struct {
	Items   []ExpenseResponse `json:"items"`
	Limit   int               `json:"limit"`
	Offset  int               `json:"offset"`
	HasMore bool              `json:"has_more"`
}

type SettlementRequest struct {
	PayeeID     string `json:"payee_id"`
	PayeeEmail  string `json:"payee_email"`
	AmountCents int64  `json:"amount_cents"`
}

type SettlementResponse struct {
	ID          string    `json:"id"`
	PayerID     string    `json:"payer_id"`
	PayerEmail  string    `json:"payer_email"`
	PayeeID     string    `json:"payee_id"`
	PayeeEmail  string    `json:"payee_email"`
	AmountCents int64     `json:"amount_cents"`
	CreatedAt   time.Time `json:"created_at"`
}

type PaginatedSettlementsResponse struct {
	Items   []SettlementResponse `json:"items"`
	Limit   int                  `json:"limit"`
	Offset  int                  `json:"offset"`
	HasMore bool                 `json:"has_more"`
}

type DebtBalance struct {
	UserID       string `json:"user_id"`
	UserEmail    string `json:"user_email"`
	BalanceCents int64  `json:"balance_cents"` // Positive means they owe you, negative means you owe them
}

type SettingsResponse struct {
	NotificationsEnabled bool `json:"notifications_enabled"`
}

type UpdateSettingsRequest struct {
	NotificationsEnabled bool `json:"notifications_enabled"`
}
