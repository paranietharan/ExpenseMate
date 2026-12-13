package middleware

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type mockLimiter struct {
	allow      bool
	retryAfter time.Duration
	err        error
	seenKey    string
}

func (m *mockLimiter) Allow(_ context.Context, key string, _ int, _ time.Duration) (bool, time.Duration, error) {
	m.seenKey = key
	return m.allow, m.retryAfter, m.err
}

func TestRateLimitMiddleware(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Run("extracts first X-Forwarded-For IP and allows", func(t *testing.T) {
		lim := &mockLimiter{allow: true}
		h := RateLimitMiddleware(lim, "auth", 10, time.Minute, logger)(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.Header.Set("X-Forwarded-For", "203.0.113.5, 10.0.0.1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if lim.seenKey != "ratelimit:auth:203.0.113.5" {
			t.Errorf("unexpected key: %s", lim.seenKey)
		}
	})

	t.Run("returns 429 when blocked", func(t *testing.T) {
		lim := &mockLimiter{allow: false, retryAfter: 12 * time.Second}
		h := RateLimitMiddleware(lim, "api", 10, time.Minute, logger)(okHandler)

		req := httptest.NewRequest(http.MethodGet, "/expenses", nil)
		req.RemoteAddr = "198.51.100.2:4444"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
		if rec.Header().Get("Retry-After") != "12" {
			t.Errorf("expected Retry-After=12, got %q", rec.Header().Get("Retry-After"))
		}
	})

	t.Run("fails open on limiter backend error", func(t *testing.T) {
		lim := &mockLimiter{err: errors.New("redis down")}
		h := RateLimitMiddleware(lim, "api", 10, time.Minute, logger)(okHandler)

		req := httptest.NewRequest(http.MethodGet, "/expenses", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected fail-open 200, got %d", rec.Code)
		}
	})
}
