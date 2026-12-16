package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"auth-service/internal/database"
	"auth-service/internal/dto"

	"github.com/lib/pq"
)

var (
	ErrNotFound         = errors.New("not found")
	ErrConflict         = errors.New("conflict")
	ErrInvalidInput     = errors.New("invalid input")
	ErrForbidden        = errors.New("forbidden")
	ErrBlocked          = errors.New("action blocked")
	ErrAlreadyProcessed = errors.New("already processed")
)

type UserRepository interface {
	CreateUser(ctx context.Context, email, passwordHash, name string) error
	VerifyUser(ctx context.Context, email string) error
	GetUserByEmail(ctx context.Context, email string) (*database.User, error)
	GetUserByID(ctx context.Context, id string) (*database.User, error)
	GetVerifiedUserByEmail(ctx context.Context, email string) (*dto.UserSearchResponse, error)
	EmailExists(ctx context.Context, email string) (bool, error)
	UpdatePasswordByEmail(ctx context.Context, email, passwordHash string) error
	UpdatePasswordByID(ctx context.Context, userID, passwordHash string) error
	EnableTOTP(ctx context.Context, userID, encryptedSecret string) error
	DisableTOTP(ctx context.Context, userID string) error
	SetEmailMFA(ctx context.Context, userID string, enabled bool) error
	UpdateName(ctx context.Context, userID, name string) error
	UpdateAvatar(ctx context.Context, userID, avatarURL string) error
	UpdateEmail(ctx context.Context, userID, newEmail string) error
	Ping(ctx context.Context) error
}

type SocialRepository interface {
	IsBlocked(ctx context.Context, userA, userB string) (bool, error)
	AreFriends(ctx context.Context, userA, userB string) (bool, error)
	HasPendingFriendRequest(ctx context.Context, userA, userB string) (bool, error)
	UpsertFriendRequest(ctx context.Context, senderID, receiverID string) error
	AcceptFriendRequest(ctx context.Context, requestID, receiverID string) error
	RejectFriendRequest(ctx context.Context, requestID, receiverID string) error
	BlockUser(ctx context.Context, blockerID, blockedID string) error
	UnblockUser(ctx context.Context, blockerID, blockedID string) error
	ListFriends(ctx context.Context, userID string) ([]dto.UserSearchResponse, error)
	ListBlockedUsers(ctx context.Context, userID string) ([]dto.UserSearchResponse, error)
	ListFriendRequests(ctx context.Context, userID string) ([]dto.FriendRequestResponse, error)
}

type PostgresRepo struct {
	db *sql.DB
}

func NewPostgresRepo(db *sql.DB) *PostgresRepo {
	return &PostgresRepo{db: db}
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
		case "22P02", "23503":
			return ErrInvalidInput
		}
	}
	return err
}

func (r *PostgresRepo) Ping(ctx context.Context) error {
	return r.db.PingContext(ctx)
}

func (r *PostgresRepo) CreateUser(ctx context.Context, email, passwordHash, name string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO users (email, password_hash, name) VALUES ($1, $2, $3)`,
		email, passwordHash, name,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) VerifyUser(ctx context.Context, email string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET is_verified = TRUE, updated_at = NOW() WHERE email = $1`,
		email,
	)
	if err != nil {
		return mapPQError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PostgresRepo) GetUserByEmail(ctx context.Context, email string) (*database.User, error) {
	var u database.User
	err := r.db.QueryRowContext(ctx, `
		SELECT id, email, password_hash, role, totp_secret, totp_enabled, email_mfa_enabled, is_verified, name, avatar_url
		FROM users WHERE email = $1
	`, email).Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.TOTPSecret,
		&u.TOTPEnabled, &u.EmailMFAEnabled, &u.IsVerified, &u.Name, &u.AvatarURL,
	)
	if err != nil {
		return nil, mapPQError(err)
	}
	return &u, nil
}

func (r *PostgresRepo) GetUserByID(ctx context.Context, id string) (*database.User, error) {
	var u database.User
	err := r.db.QueryRowContext(ctx, `
		SELECT id, email, password_hash, role, totp_secret, totp_enabled, email_mfa_enabled, is_verified, name, avatar_url
		FROM users WHERE id = $1
	`, id).Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.TOTPSecret,
		&u.TOTPEnabled, &u.EmailMFAEnabled, &u.IsVerified, &u.Name, &u.AvatarURL,
	)
	if err != nil {
		return nil, mapPQError(err)
	}
	return &u, nil
}

func (r *PostgresRepo) GetVerifiedUserByEmail(ctx context.Context, email string) (*dto.UserSearchResponse, error) {
	var u dto.UserSearchResponse
	err := r.db.QueryRowContext(ctx, `
		SELECT id, email, name, avatar_url
		FROM users
		WHERE email = $1 AND is_verified = TRUE
	`, email).Scan(&u.UserID, &u.Email, &u.Name, &u.AvatarURL)
	if err != nil {
		return nil, mapPQError(err)
	}
	return &u, nil
}

func (r *PostgresRepo) EmailExists(ctx context.Context, email string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists)
	return exists, mapPQError(err)
}

func (r *PostgresRepo) UpdatePasswordByEmail(ctx context.Context, email, passwordHash string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET password_hash = $1, is_verified = TRUE, updated_at = NOW() WHERE email = $2`,
		passwordHash, email,
	)
	if err != nil {
		return mapPQError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PostgresRepo) UpdatePasswordByID(ctx context.Context, userID, passwordHash string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET password_hash = $1, updated_at = NOW() WHERE id = $2`,
		passwordHash, userID,
	)
	if err != nil {
		return mapPQError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PostgresRepo) EnableTOTP(ctx context.Context, userID, encryptedSecret string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = $1, totp_enabled = TRUE, updated_at = NOW() WHERE id = $2`,
		encryptedSecret, userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) DisableTOTP(ctx context.Context, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = NULL, totp_enabled = FALSE, updated_at = NOW() WHERE id = $1`,
		userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) SetEmailMFA(ctx context.Context, userID string, enabled bool) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET email_mfa_enabled = $1, updated_at = NOW() WHERE id = $2`,
		enabled, userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) UpdateName(ctx context.Context, userID, name string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET name = $1, updated_at = NOW() WHERE id = $2`,
		name, userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) UpdateAvatar(ctx context.Context, userID, avatarURL string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET avatar_url = $1, updated_at = NOW() WHERE id = $2`,
		avatarURL, userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) UpdateEmail(ctx context.Context, userID, newEmail string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET email = $1, updated_at = NOW() WHERE id = $2`,
		newEmail, userID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) IsBlocked(ctx context.Context, userA, userB string) (bool, error) {
	var blocked bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM blocks
			WHERE (blocker_id = $1 AND blocked_id = $2)
			   OR (blocker_id = $2 AND blocked_id = $1)
		)
	`, userA, userB).Scan(&blocked)
	return blocked, mapPQError(err)
}

func (r *PostgresRepo) AreFriends(ctx context.Context, userA, userB string) (bool, error) {
	u1, u2 := userA, userB
	if u1 > u2 {
		u1, u2 = u2, u1
	}
	var friends bool
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM friendships WHERE user_id_1 = $1 AND user_id_2 = $2)`,
		u1, u2,
	).Scan(&friends)
	return friends, mapPQError(err)
}

func (r *PostgresRepo) HasPendingFriendRequest(ctx context.Context, userA, userB string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM friend_requests
			WHERE status = 'pending'
			  AND ((sender_id = $1 AND receiver_id = $2) OR (sender_id = $2 AND receiver_id = $1))
		)
	`, userA, userB).Scan(&exists)
	return exists, mapPQError(err)
}

func (r *PostgresRepo) UpsertFriendRequest(ctx context.Context, senderID, receiverID string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO friend_requests (sender_id, receiver_id, status)
		VALUES ($1, $2, 'pending')
		ON CONFLICT (sender_id, receiver_id)
		DO UPDATE SET status = 'pending', updated_at = NOW()
	`, senderID, receiverID)
	return mapPQError(err)
}

func (r *PostgresRepo) AcceptFriendRequest(ctx context.Context, requestID, receiverID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var senderID, actualReceiverID, status string
	err = tx.QueryRowContext(ctx,
		`SELECT sender_id, receiver_id, status FROM friend_requests WHERE id = $1 FOR UPDATE`,
		requestID,
	).Scan(&senderID, &actualReceiverID, &status)
	if err != nil {
		return mapPQError(err)
	}

	if actualReceiverID != receiverID {
		return ErrForbidden
	}
	if status != "pending" {
		return ErrAlreadyProcessed
	}

	var isBlocked bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM blocks
			WHERE (blocker_id = $1 AND blocked_id = $2)
			   OR (blocker_id = $2 AND blocked_id = $1)
		)
	`, senderID, receiverID).Scan(&isBlocked); err != nil {
		return mapPQError(err)
	}
	if isBlocked {
		return ErrBlocked
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE friend_requests SET status = 'accepted', updated_at = NOW() WHERE id = $1 AND status = 'pending'`,
		requestID,
	)
	if err != nil {
		return mapPQError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAlreadyProcessed
	}

	u1, u2 := senderID, receiverID
	if u1 > u2 {
		u1, u2 = u2, u1
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO friendships (user_id_1, user_id_2) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		u1, u2,
	); err != nil {
		return mapPQError(err)
	}

	return tx.Commit()
}

func (r *PostgresRepo) RejectFriendRequest(ctx context.Context, requestID, receiverID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var actualReceiverID, status string
	err = tx.QueryRowContext(ctx,
		`SELECT receiver_id, status FROM friend_requests WHERE id = $1 FOR UPDATE`,
		requestID,
	).Scan(&actualReceiverID, &status)
	if err != nil {
		return mapPQError(err)
	}
	if actualReceiverID != receiverID {
		return ErrForbidden
	}
	if status != "pending" {
		return ErrAlreadyProcessed
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE friend_requests SET status = 'rejected', updated_at = NOW() WHERE id = $1 AND status = 'pending'`,
		requestID,
	); err != nil {
		return mapPQError(err)
	}

	return tx.Commit()
}

func (r *PostgresRepo) BlockUser(ctx context.Context, blockerID, blockedID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO blocks (blocker_id, blocked_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		blockerID, blockedID,
	); err != nil {
		return mapPQError(err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM friendships WHERE (user_id_1 = $1 AND user_id_2 = $2) OR (user_id_1 = $2 AND user_id_2 = $1)`,
		blockerID, blockedID,
	); err != nil {
		return mapPQError(err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM friend_requests WHERE (sender_id = $1 AND receiver_id = $2) OR (sender_id = $2 AND receiver_id = $1)`,
		blockerID, blockedID,
	); err != nil {
		return mapPQError(err)
	}

	return tx.Commit()
}

func (r *PostgresRepo) UnblockUser(ctx context.Context, blockerID, blockedID string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM blocks WHERE blocker_id = $1 AND blocked_id = $2`,
		blockerID, blockedID,
	)
	return mapPQError(err)
}

func (r *PostgresRepo) ListFriends(ctx context.Context, userID string) ([]dto.UserSearchResponse, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.id, u.email, u.name, u.avatar_url
		FROM friendships f
		JOIN users u ON (f.user_id_1 = $1 AND u.id = f.user_id_2) OR (f.user_id_2 = $1 AND u.id = f.user_id_1)
	`, userID)
	if err != nil {
		return nil, mapPQError(err)
	}
	defer rows.Close()

	friends := []dto.UserSearchResponse{}
	for rows.Next() {
		var f dto.UserSearchResponse
		if err := rows.Scan(&f.UserID, &f.Email, &f.Name, &f.AvatarURL); err != nil {
			return nil, err
		}
		friends = append(friends, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return friends, nil
}

func (r *PostgresRepo) ListBlockedUsers(ctx context.Context, userID string) ([]dto.UserSearchResponse, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.id, u.email, u.name, u.avatar_url
		FROM blocks b
		JOIN users u ON u.id = b.blocked_id
		WHERE b.blocker_id = $1
	`, userID)
	if err != nil {
		return nil, mapPQError(err)
	}
	defer rows.Close()

	blocked := []dto.UserSearchResponse{}
	for rows.Next() {
		var b dto.UserSearchResponse
		if err := rows.Scan(&b.UserID, &b.Email, &b.Name, &b.AvatarURL); err != nil {
			return nil, err
		}
		blocked = append(blocked, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return blocked, nil
}

func (r *PostgresRepo) ListFriendRequests(ctx context.Context, userID string) ([]dto.FriendRequestResponse, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.id, r.sender_id, u.email, r.receiver_id, r.status, r.created_at
		FROM friend_requests r
		JOIN users u ON u.id = r.sender_id
		WHERE r.receiver_id = $1 AND r.status = 'pending'
	`, userID)
	if err != nil {
		return nil, mapPQError(err)
	}
	defer rows.Close()

	requests := []dto.FriendRequestResponse{}
	for rows.Next() {
		var req dto.FriendRequestResponse
		var createdAt time.Time
		if err := rows.Scan(&req.ID, &req.SenderID, &req.SenderEmail, &req.ReceiverID, &req.Status, &createdAt); err != nil {
			return nil, err
		}
		req.CreatedAt = createdAt.Format(time.RFC3339)
		requests = append(requests, req)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return requests, nil
}
