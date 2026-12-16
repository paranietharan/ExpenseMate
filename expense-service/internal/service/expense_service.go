package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"expense-service/internal/authclient"
	"expense-service/internal/dto"
	"expense-service/internal/money"
	"expense-service/internal/rabbitmq"
	"expense-service/internal/repository"
)

var (
	ErrValidation  = errors.New("validation error")
	ErrParticipant = errors.New("participant resolution failed")
)

type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

func (e *ValidationError) Unwrap() error {
	return ErrValidation
}

func validationErr(msg string) error {
	return &ValidationError{Message: msg}
}

type ExpenseService struct {
	repo         repository.ExpenseRepository
	userResolver authclient.UserResolver
	publisher    rabbitmq.EventPublisher
	logger       *slog.Logger
}

func NewExpenseService(
	repo repository.ExpenseRepository,
	userResolver authclient.UserResolver,
	publisher rabbitmq.EventPublisher,
	logger *slog.Logger,
) *ExpenseService {
	if logger == nil {
		logger = slog.Default()
	}
	return &ExpenseService{
		repo:         repo,
		userResolver: userResolver,
		publisher:    publisher,
		logger:       logger,
	}
}

func normalizeEmail(email string) string {
	return strings.TrimSpace(strings.ToLower(email))
}

func (s *ExpenseService) resolveSplitsAndValidate(
	ctx context.Context,
	authUserID, authUserEmail, requestID string,
	req dto.CreateExpenseRequest,
	defaultPayerID, defaultPayerEmail string,
) (description string, payerID, payerEmail string, resolvedSplits []dto.ExpenseSplit, err error) {
	description = strings.TrimSpace(req.Description)
	if description == "" || len(description) > 255 {
		return "", "", "", nil, validationErr("Description must be between 1 and 255 characters")
	}
	if req.AmountCents <= 0 {
		return "", "", "", nil, validationErr("Amount in cents must be positive")
	}
	if len(req.Splits) < 2 || len(req.Splits) > 10 {
		return "", "", "", nil, validationErr("An expense must be shared between 2 to 10 people")
	}

	resolvedByEmail := make(map[string]string, len(req.Splits))
	resolvedSplits = make([]dto.ExpenseSplit, 0, len(req.Splits))
	seenUsers := make(map[string]struct{}, len(req.Splits))
	var splitSum int64

	for _, split := range req.Splits {
		if split.AmountCents <= 0 {
			return "", "", "", nil, validationErr("Each split amount_cents must be positive")
		}
		splitEmail := normalizeEmail(split.UserEmail)
		splitID := strings.TrimSpace(split.UserID)

		if splitEmail == "" && splitID == "" {
			return "", "", "", nil, validationErr("Each split must specify user_email or user_id")
		}

		if splitEmail == authUserEmail {
			if splitID != "" && splitID != authUserID {
				return "", "", "", nil, validationErr("Split user_id does not match authenticated user email")
			}
			splitID = authUserID
		} else if splitEmail != "" {
			if s.userResolver == nil {
				if splitID == "" {
					return "", "", "", nil, validationErr("Participant user_id is required when user resolver is unavailable")
				}
			} else {
				resolvedID, canonEmail, err := s.userResolver.ResolveByEmail(ctx, splitEmail, requestID)
				if err != nil {
					if errors.Is(err, authclient.ErrUserNotFound) {
						return "", "", "", nil, validationErr(fmt.Sprintf("Participant %s is not a verified ExpenseMate user", splitEmail))
					}
					return "", "", "", nil, fmt.Errorf("%w: %v", ErrParticipant, err)
				}
				if splitID != "" && splitID != resolvedID {
					return "", "", "", nil, validationErr(fmt.Sprintf("Split user_id does not match registered user for %s", splitEmail))
				}
				splitID = resolvedID
				splitEmail = canonEmail
			}
		}

		if _, dup := seenUsers[splitID]; dup {
			return "", "", "", nil, validationErr("Duplicate participant in expense splits")
		}
		seenUsers[splitID] = struct{}{}
		if splitEmail != "" {
			resolvedByEmail[splitEmail] = splitID
		}

		splitSum += split.AmountCents
		resolvedSplits = append(resolvedSplits, dto.ExpenseSplit{
			UserID:      splitID,
			UserEmail:   splitEmail,
			AmountCents: split.AmountCents,
		})
	}

	if splitSum != req.AmountCents {
		return "", "", "", nil, validationErr(fmt.Sprintf("Sum of splits (%d) must equal total amount_cents (%d)", splitSum, req.AmountCents))
	}

	// Resolve payer
	if req.PayerEmail != nil && normalizeEmail(*req.PayerEmail) != "" {
		payerEmail = normalizeEmail(*req.PayerEmail)
		if payerEmail == authUserEmail {
			payerID = authUserID
		} else if id, ok := resolvedByEmail[payerEmail]; ok {
			payerID = id
		} else if s.userResolver != nil {
			resolvedID, canonEmail, err := s.userResolver.ResolveByEmail(ctx, payerEmail, requestID)
			if err != nil {
				if errors.Is(err, authclient.ErrUserNotFound) {
					return "", "", "", nil, validationErr(fmt.Sprintf("Payer %s is not a verified ExpenseMate user", payerEmail))
				}
				return "", "", "", nil, fmt.Errorf("%w: %v", ErrParticipant, err)
			}
			payerID = resolvedID
			payerEmail = canonEmail
		} else {
			return "", "", "", nil, validationErr("Unknown payer email")
		}
	} else {
		payerID = defaultPayerID
		payerEmail = defaultPayerEmail
	}

	// Caller must be either the payer or one of the participants.
	_, callerInSplits := seenUsers[authUserID]
	if payerID != authUserID && !callerInSplits {
		return "", "", "", nil, validationErr("Authenticated user must be the payer or a participant in the expense")
	}

	return description, payerID, payerEmail, resolvedSplits, nil
}

func (s *ExpenseService) CreateExpense(
	ctx context.Context,
	authUserID, authUserEmail, idempotencyKey, requestID string,
	req dto.CreateExpenseRequest,
) (*dto.ExpenseResponse, *repository.IdempotencyResult, error) {
	authUserEmail = normalizeEmail(authUserEmail)

	description, payerID, payerEmail, resolvedSplits, err := s.resolveSplitsAndValidate(
		ctx, authUserID, authUserEmail, requestID, req, authUserID, authUserEmail,
	)
	if err != nil {
		return nil, nil, err
	}

	exp := dto.ExpenseResponse{
		Description:  description,
		AmountCents:  req.AmountCents,
		PayerID:      payerID,
		PayerEmail:   payerEmail,
		CreatorID:    authUserID,
		CreatorEmail: authUserEmail,
		Splits:       resolvedSplits,
	}

	created, replay, err := s.repo.CreateExpense(ctx, exp, idempotencyKey)
	if err != nil {
		return nil, nil, err
	}
	if replay != nil {
		return nil, replay, nil
	}

	if s.publisher != nil {
		for _, split := range resolvedSplits {
			if split.UserID == authUserID || split.UserEmail == "" {
				continue
			}
			meta := map[string]string{
				"sender_email": authUserEmail,
				"description":  description,
				"amount":       money.FormatCents(req.AmountCents),
			}
			if requestID != "" {
				meta["request_id"] = requestID
			}
			if pubErr := s.publisher.PublishNotification(ctx, "expense.expense_added", split.UserEmail, "expense_added", meta); pubErr != nil {
				s.logger.Error("failed to enqueue expense notification", "email", split.UserEmail, "error", pubErr, "request_id", requestID)
			}
		}
	}

	return created, nil, nil
}

func (s *ExpenseService) ListExpenses(ctx context.Context, userID string, limit, offset int) (*dto.PaginatedExpensesResponse, error) {
	items, hasMore, err := s.repo.ListExpenses(ctx, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	return &dto.PaginatedExpensesResponse{
		Items:   items,
		Limit:   limit,
		Offset:  offset,
		HasMore: hasMore,
	}, nil
}

func (s *ExpenseService) UpdateExpense(
	ctx context.Context,
	expenseID, authUserID, authUserEmail, requestID string,
	req dto.CreateExpenseRequest,
) error {
	if strings.TrimSpace(expenseID) == "" {
		return validationErr("Expense ID is required")
	}
	authUserEmail = normalizeEmail(authUserEmail)

	existing, err := s.repo.GetExpenseByID(ctx, expenseID)
	if err != nil {
		return err
	}
	if existing.PayerID != authUserID && existing.CreatorID != authUserID {
		return repository.ErrForbidden
	}

	description, payerID, payerEmail, resolvedSplits, err := s.resolveSplitsAndValidate(
		ctx, authUserID, authUserEmail, requestID, req, existing.PayerID, existing.PayerEmail,
	)
	if err != nil {
		return err
	}

	updated := dto.ExpenseResponse{
		ID:          expenseID,
		Description: description,
		AmountCents: req.AmountCents,
		PayerID:     payerID,
		PayerEmail:  payerEmail,
		Splits:      resolvedSplits,
	}

	return s.repo.UpdateExpense(ctx, expenseID, authUserID, updated)
}

func (s *ExpenseService) DeleteExpense(ctx context.Context, expenseID, authUserID string) error {
	if strings.TrimSpace(expenseID) == "" {
		return validationErr("Expense ID is required")
	}
	return s.repo.DeleteExpense(ctx, expenseID, authUserID)
}

func (s *ExpenseService) GetBalances(ctx context.Context, userID string) ([]dto.DebtBalance, error) {
	return s.repo.GetBalances(ctx, userID)
}

func (s *ExpenseService) SettleDebt(
	ctx context.Context,
	authUserID, authUserEmail, idempotencyKey, requestID string,
	req dto.SettlementRequest,
) (*dto.SettlementResponse, *repository.IdempotencyResult, error) {
	authUserEmail = normalizeEmail(authUserEmail)
	payeeID := strings.TrimSpace(req.PayeeID)
	payeeEmail := normalizeEmail(req.PayeeEmail)

	if req.AmountCents <= 0 {
		return nil, nil, validationErr("Positive amount_cents is required")
	}
	if payeeID == "" && payeeEmail == "" {
		return nil, nil, validationErr("payee_id or payee_email is required")
	}

	if payeeEmail != "" && s.userResolver != nil {
		resolvedID, canonEmail, err := s.userResolver.ResolveByEmail(ctx, payeeEmail, requestID)
		if err != nil {
			if errors.Is(err, authclient.ErrUserNotFound) {
				return nil, nil, validationErr("Payee is not a verified ExpenseMate user")
			}
			return nil, nil, fmt.Errorf("%w: %v", ErrParticipant, err)
		}
		if payeeID != "" && payeeID != resolvedID {
			return nil, nil, validationErr("payee_id does not match registered user for payee_email")
		}
		payeeID = resolvedID
		payeeEmail = canonEmail
	}

	if payeeID == "" || payeeEmail == "" {
		return nil, nil, validationErr("Both payee_id and payee_email are required")
	}
	if payeeID == authUserID {
		return nil, nil, validationErr("You cannot settle a debt with yourself")
	}

	netBalance, err := s.repo.GetBalanceWithUser(ctx, authUserID, payeeID)
	if err != nil {
		return nil, nil, err
	}
	if netBalance >= 0 {
		return nil, nil, validationErr("You do not owe an outstanding balance to this user")
	}
	owedCents := -netBalance
	if req.AmountCents > owedCents {
		return nil, nil, validationErr(fmt.Sprintf("Settlement amount (%d) exceeds owed balance (%d)", req.AmountCents, owedCents))
	}

	settlement := dto.SettlementResponse{
		PayerID:     authUserID,
		PayerEmail:  authUserEmail,
		PayeeID:     payeeID,
		PayeeEmail:  payeeEmail,
		AmountCents: req.AmountCents,
	}

	created, replay, err := s.repo.CreateSettlement(ctx, settlement, idempotencyKey)
	if err != nil {
		return nil, nil, err
	}
	if replay != nil {
		return nil, replay, nil
	}

	if s.publisher != nil {
		meta := map[string]string{
			"sender_email": authUserEmail,
			"payee_email":  payeeEmail,
			"amount":       money.FormatCents(req.AmountCents),
		}
		if requestID != "" {
			meta["request_id"] = requestID
		}
		if pubErr := s.publisher.PublishNotification(ctx, "expense.settlement_added", payeeEmail, "settlement_added", meta); pubErr != nil {
			s.logger.Error("failed to enqueue settlement notification", "email", payeeEmail, "error", pubErr, "request_id", requestID)
		}
	}

	return created, nil, nil
}

func (s *ExpenseService) ListSettlements(ctx context.Context, userID string, limit, offset int) (*dto.PaginatedSettlementsResponse, error) {
	items, hasMore, err := s.repo.ListSettlements(ctx, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	return &dto.PaginatedSettlementsResponse{
		Items:   items,
		Limit:   limit,
		Offset:  offset,
		HasMore: hasMore,
	}, nil
}

func (s *ExpenseService) GetSettingsByUserID(ctx context.Context, userID string) (bool, error) {
	return s.repo.GetSettingsByUserID(ctx, userID)
}

func (s *ExpenseService) GetSettingsByEmail(ctx context.Context, email string) (bool, error) {
	return s.repo.GetSettingsByEmail(ctx, normalizeEmail(email))
}

func (s *ExpenseService) UpdateSettings(ctx context.Context, userID, userEmail string, enabled bool) error {
	userEmail = normalizeEmail(userEmail)
	if userEmail == "" {
		return validationErr("User email header is required to update settings")
	}
	return s.repo.UpsertSettings(ctx, userID, userEmail, enabled)
}

func (s *ExpenseService) Ping(ctx context.Context) error {
	return s.repo.Ping(ctx)
}
