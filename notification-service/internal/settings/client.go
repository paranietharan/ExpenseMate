package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Checker interface {
	IsEnabled(ctx context.Context, email string) bool
}

type HTTPClient struct {
	baseURL       string
	internalToken string
	client        *http.Client
	logger        *slog.Logger
}

func NewHTTPClient(baseURL, internalToken string, logger *slog.Logger) *HTTPClient {
	if logger == nil {
		logger = slog.Default()
	}
	return &HTTPClient{
		baseURL:       strings.TrimRight(baseURL, "/"),
		internalToken: internalToken,
		client:        &http.Client{Timeout: 2 * time.Second},
		logger:        logger,
	}
}

func (c *HTTPClient) IsEnabled(ctx context.Context, email string) bool {
	endpoint := fmt.Sprintf("%s/internal/settings?email=%s", c.baseURL, url.QueryEscape(strings.TrimSpace(strings.ToLower(email))))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		c.logger.Warn("failed to construct settings request, defaulting to enabled", "error", err)
		return true
	}
	req.Header.Set("X-Internal-Token", c.internalToken)

	resp, err := c.client.Do(req)
	if err != nil {
		c.logger.Warn("expense-service settings lookup failed, defaulting to enabled", "error", err)
		return true
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		c.logger.Warn("expense-service settings lookup returned non-200 status, defaulting to enabled", "status", resp.StatusCode)
		return true
	}

	var data struct {
		NotificationsEnabled bool `json:"notifications_enabled"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		c.logger.Warn("failed to decode settings response, defaulting to enabled", "error", err)
		return true
	}

	return data.NotificationsEnabled
}
