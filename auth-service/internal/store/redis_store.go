package store

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrNotFound       = errors.New("not found")
	ErrInvalidOTP     = errors.New("invalid verification code")
	ErrOTPMaxAttempts = errors.New("maximum verification attempts exceeded")
)

type SessionData struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

type TempLoginData struct {
	UserID         string   `json:"user_id"`
	Methods        []string `json:"methods"` // ["totp", "email"]
	SelectedMethod string   `json:"selected_method,omitempty"`
	EmailCode      string   `json:"email_code,omitempty"`
	Attempts       int      `json:"attempts"`
}

type OTPRecord struct {
	Code     string `json:"code"`
	Attempts int    `json:"attempts"`
	Meta     string `json:"meta,omitempty"`
}

type SessionStore interface {
	SaveSession(ctx context.Context, sessionID, userID, email string, ttl time.Duration) error
	GetSession(ctx context.Context, sessionID string) (*SessionData, error)
	DeleteSession(ctx context.Context, sessionID string) error
	RevokeAllUserSessions(ctx context.Context, userID string) error
	UpdateUserSessionsEmail(ctx context.Context, userID, newEmail string) error

	SaveTempLogin(ctx context.Context, tempToken string, data *TempLoginData, ttl time.Duration) error
	GetTempLogin(ctx context.Context, tempToken string) (*TempLoginData, error)
	RecordFailedTempLogin(ctx context.Context, tempToken string, maxAttempts int) error
	DeleteTempLogin(ctx context.Context, tempToken string) error

	SaveOTP(ctx context.Context, key, code, meta string, ttl time.Duration) error
	VerifyOTP(ctx context.Context, key, providedCode string, maxAttempts int) (meta string, err error)

	SetPendingValue(ctx context.Context, key, value string, ttl time.Duration) error
	GetPendingValue(ctx context.Context, key string) (string, error)
	DeleteKey(ctx context.Context, key string) error
	IncrementAttempts(ctx context.Context, key string, maxAttempts int, ttl time.Duration) (exceeded bool, err error)
	CheckAndMarkTOTPUsed(ctx context.Context, userID string, step int64) (alreadyUsed bool, err error)

	Ping(ctx context.Context) error
}

type RedisStore struct {
	client *redis.Client
}

func InitRedis(ctx context.Context, host, port, password string) (*redis.Client, error) {
	addr := fmt.Sprintf("%s:%s", host, port)
	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
		DB:       0,
	})

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("failed to connect to redis: %w", err)
	}

	return client, nil
}

func NewRedisStore(client *redis.Client) *RedisStore {
	return &RedisStore{client: client}
}

func sessionKey(sessionID string) string {
	return fmt.Sprintf("session:%s", sessionID)
}

func userSessionsKey(userID string) string {
	return fmt.Sprintf("user_sessions:%s", userID)
}

func tempLoginKey(tempToken string) string {
	return fmt.Sprintf("temp_login:%s", tempToken)
}

func (s *RedisStore) SaveSession(ctx context.Context, sessionID, userID, email string, ttl time.Duration) error {
	jsonData, err := json.Marshal(SessionData{
		UserID: userID,
		Email:  email,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal session: %w", err)
	}

	uKey := userSessionsKey(userID)
	pipe := s.client.TxPipeline()
	pipe.Set(ctx, sessionKey(sessionID), jsonData, ttl)
	pipe.SAdd(ctx, uKey, sessionID)
	pipe.Expire(ctx, uKey, ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("failed to save session in redis: %w", err)
	}
	return nil
}

func (s *RedisStore) GetSession(ctx context.Context, sessionID string) (*SessionData, error) {
	val, err := s.client.Get(ctx, sessionKey(sessionID)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	var data SessionData
	if err := json.Unmarshal([]byte(val), &data); err != nil {
		return nil, err
	}
	if data.UserID == "" {
		return nil, ErrNotFound
	}
	return &data, nil
}

func (s *RedisStore) DeleteSession(ctx context.Context, sessionID string) error {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}

	pipe := s.client.TxPipeline()
	pipe.Del(ctx, sessionKey(sessionID))
	if sess != nil && sess.UserID != "" {
		pipe.SRem(ctx, userSessionsKey(sess.UserID), sessionID)
	}
	_, execErr := pipe.Exec(ctx)
	return execErr
}

func (s *RedisStore) RevokeAllUserSessions(ctx context.Context, userID string) error {
	uKey := userSessionsKey(userID)
	sessionIDs, err := s.client.SMembers(ctx, uKey).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return err
	}

	pipe := s.client.TxPipeline()
	for _, sid := range sessionIDs {
		pipe.Del(ctx, sessionKey(sid))
	}
	pipe.Del(ctx, uKey)
	_, err = pipe.Exec(ctx)
	return err
}

func (s *RedisStore) UpdateUserSessionsEmail(ctx context.Context, userID, newEmail string) error {
	uKey := userSessionsKey(userID)
	sessionIDs, err := s.client.SMembers(ctx, uKey).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil
		}
		return err
	}

	for _, sid := range sessionIDs {
		sKey := sessionKey(sid)
		val, err := s.client.Get(ctx, sKey).Result()
		if errors.Is(err, redis.Nil) {
			_ = s.client.SRem(ctx, uKey, sid).Err()
			continue
		}
		if err != nil {
			return err
		}

		var data SessionData
		if err := json.Unmarshal([]byte(val), &data); err != nil {
			continue
		}
		data.Email = newEmail
		updated, err := json.Marshal(data)
		if err != nil {
			return err
		}

		ttl, err := s.client.TTL(ctx, sKey).Result()
		if err != nil || ttl <= 0 {
			ttl = 7 * 24 * time.Hour
		}
		if err := s.client.Set(ctx, sKey, updated, ttl).Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *RedisStore) SaveTempLogin(ctx context.Context, tempToken string, data *TempLoginData, ttl time.Duration) error {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal temp login: %w", err)
	}
	if err := s.client.Set(ctx, tempLoginKey(tempToken), jsonData, ttl).Err(); err != nil {
		return fmt.Errorf("failed to save temp login in redis: %w", err)
	}
	return nil
}

func (s *RedisStore) GetTempLogin(ctx context.Context, tempToken string) (*TempLoginData, error) {
	val, err := s.client.Get(ctx, tempLoginKey(tempToken)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	var data TempLoginData
	if err := json.Unmarshal([]byte(val), &data); err != nil {
		return nil, err
	}
	return &data, nil
}

func (s *RedisStore) RecordFailedTempLogin(ctx context.Context, tempToken string, maxAttempts int) error {
	key := tempLoginKey(tempToken)
	data, err := s.GetTempLogin(ctx, tempToken)
	if err != nil {
		return err
	}

	data.Attempts++
	if maxAttempts > 0 && data.Attempts >= maxAttempts {
		_ = s.client.Del(ctx, key).Err()
		return ErrOTPMaxAttempts
	}

	ttl, err := s.client.TTL(ctx, key).Result()
	if err != nil || ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return s.SaveTempLogin(ctx, tempToken, data, ttl)
}

func (s *RedisStore) DeleteTempLogin(ctx context.Context, tempToken string) error {
	return s.client.Del(ctx, tempLoginKey(tempToken)).Err()
}

func (s *RedisStore) SaveOTP(ctx context.Context, key, code, meta string, ttl time.Duration) error {
	rec := OTPRecord{
		Code:     code,
		Attempts: 0,
		Meta:     meta,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, key, raw, ttl).Err()
}

func (s *RedisStore) VerifyOTP(ctx context.Context, key, providedCode string, maxAttempts int) (string, error) {
	val, err := s.client.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return "", ErrNotFound
		}
		return "", err
	}

	var rec OTPRecord
	if err := json.Unmarshal([]byte(val), &rec); err != nil {
		return "", err
	}

	if subtle.ConstantTimeCompare([]byte(rec.Code), []byte(providedCode)) == 1 {
		_ = s.client.Del(ctx, key).Err()
		return rec.Meta, nil
	}

	rec.Attempts++
	if maxAttempts > 0 && rec.Attempts >= maxAttempts {
		_ = s.client.Del(ctx, key).Err()
		return "", ErrOTPMaxAttempts
	}

	ttl, err := s.client.TTL(ctx, key).Result()
	if err != nil || ttl <= 0 {
		ttl = 5 * time.Minute
	}
	updated, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	if err := s.client.Set(ctx, key, updated, ttl).Err(); err != nil {
		return "", err
	}
	return "", ErrInvalidOTP
}

func (s *RedisStore) SetPendingValue(ctx context.Context, key, value string, ttl time.Duration) error {
	return s.client.Set(ctx, key, value, ttl).Err()
}

func (s *RedisStore) GetPendingValue(ctx context.Context, key string) (string, error) {
	val, err := s.client.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return "", ErrNotFound
		}
		return "", err
	}
	return val, nil
}

func (s *RedisStore) DeleteKey(ctx context.Context, key string) error {
	return s.client.Del(ctx, key).Err()
}

func (s *RedisStore) IncrementAttempts(ctx context.Context, key string, maxAttempts int, ttl time.Duration) (bool, error) {
	count, err := s.client.Incr(ctx, key).Result()
	if err != nil {
		return false, err
	}
	if count == 1 {
		_ = s.client.Expire(ctx, key, ttl).Err()
	}
	if maxAttempts > 0 && int(count) >= maxAttempts {
		return true, nil
	}
	return false, nil
}

func (s *RedisStore) CheckAndMarkTOTPUsed(ctx context.Context, userID string, step int64) (bool, error) {
	key := fmt.Sprintf("totp_used:%s:%s", userID, strconv.FormatInt(step, 10))
	ok, err := s.client.SetNX(ctx, key, "1", 90*time.Second).Result()
	if err != nil {
		return false, err
	}
	// If SetNX returned false, the step was already used.
	return !ok, nil
}

func (s *RedisStore) Ping(ctx context.Context) error {
	return s.client.Ping(ctx).Err()
}
