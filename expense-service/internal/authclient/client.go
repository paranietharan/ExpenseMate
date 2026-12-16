package authclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	ErrUserNotFound    = errors.New("user not found in auth service")
	ErrAuthUnavailable = errors.New("auth service unavailable")
)

// UserResolver resolves verified user identities from auth-service so expense-service
// never creates synthetic mismatched UUIDs.
type UserResolver interface {
	ResolveByEmail(ctx context.Context, email, requestID string) (userID string, normalizedEmail string, err error)
}

type HTTPAuthClient struct {
	baseURL       string
	internalToken string
	client        *http.Client
}

func NewHTTPAuthClient(baseURL, internalToken string) *HTTPAuthClient {
	return &HTTPAuthClient{
		baseURL:       strings.TrimRight(baseURL, "/"),
		internalToken: internalToken,
		client: &http.Client{
			Timeout: 3 * time.Second,
		},
	}
}

func (c *HTTPAuthClient) ResolveByEmail(ctx context.Context, email, requestID string) (string, string, error) {
	email = strings.TrimSpace(strings.ToLower(email))
	if email == "" {
		return "", "", ErrUserNotFound
	}

	endpoint := fmt.Sprintf("%s/internal/users/resolve?email=%s", c.baseURL, url.QueryEscape(email))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("X-Internal-Token", c.internalToken)
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrAuthUnavailable, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		var out struct {
			UserID string `json:"user_id"`
			Email  string `json:"email"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return "", "", fmt.Errorf("failed to decode auth response: %w", err)
		}
		if out.UserID == "" {
			return "", "", ErrUserNotFound
		}
		return out.UserID, strings.TrimSpace(strings.ToLower(out.Email)), nil
	case http.StatusNotFound:
		return "", "", ErrUserNotFound
	default:
		return "", "", fmt.Errorf("%w: unexpected status %d", ErrAuthUnavailable, resp.StatusCode)
	}
}
