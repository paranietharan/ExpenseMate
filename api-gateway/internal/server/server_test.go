package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"api-gateway/internal/config"
)

type fakeSessionStore struct {
	sessions map[string]*SessionData
	pingErr  error
}

func (f *fakeSessionStore) GetSession(_ context.Context, sessionID string) (*SessionData, error) {
	s, ok := f.sessions[sessionID]
	if !ok {
		return nil, ErrSessionNotFound
	}
	return s, nil
}

func (f *fakeSessionStore) Ping(_ context.Context) error {
	return f.pingErr
}

type fakeLimiter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (f *fakeLimiter) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = make(map[string]int)
	}
	f.counts[key]++
	if f.counts[key] > limit {
		return false, window, nil
	}
	return true, 0, nil
}

func roundTripHandler(h http.Handler) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Result(), nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestGateway(t *testing.T, store SessionStore, limiter *fakeLimiter, cfg config.Config) (http.Handler, *httptest.Server, *httptest.Server) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	authHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Path", r.URL.Path)
		w.Header().Set("X-Seen-User-ID", r.Header.Get("X-User-ID"))
		w.Header().Set("X-Seen-User-Email", r.Header.Get("X-User-Email"))
		w.Header().Set("X-Seen-Internal-Token", r.Header.Get("X-Internal-Token"))
		w.Header().Set("X-Seen-Request-ID", r.Header.Get("X-Request-ID"))
		w.WriteHeader(http.StatusOK)
	})
	expenseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Path", r.URL.Path)
		w.Header().Set("X-Seen-User-ID", r.Header.Get("X-User-ID"))
		w.Header().Set("X-Seen-User-Email", r.Header.Get("X-User-Email"))
		w.Header().Set("X-Seen-Internal-Token", r.Header.Get("X-Internal-Token"))
		w.Header().Set("X-Seen-Cookie", r.Header.Get("Cookie"))
		w.Header().Set("X-Seen-Request-ID", r.Header.Get("X-Request-ID"))
		w.WriteHeader(http.StatusOK)
	})

	gw, err := NewGatewayServer("http://auth.local:8081", "http://expense.local:8082", store, limiter, cfg, logger)
	if err != nil {
		t.Fatalf("failed to create gateway: %v", err)
	}
	gw.authProxy.Transport = roundTripHandler(authHandler)
	gw.expenseProxy.Transport = roundTripHandler(expenseHandler)
	return gw.Handler(), nil, nil
}

func TestGatewayStripsForgedHeaders(t *testing.T) {
	store := &fakeSessionStore{
		sessions: map[string]*SessionData{
			"valid-sess": {UserID: "real-user-123", Email: "real@example.com"},
		},
	}
	cfg := config.Config{RateLimitAuthPerMin: 100, RateLimitAPIPerMin: 100, UpstreamTimeout: 5 * time.Second}
	handler, _, _ := newTestGateway(t, store, &fakeLimiter{}, cfg)

	t.Run("strips forged headers on auth route", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.Header.Set("X-User-ID", "attacker")
		req.Header.Set("X-User-Email", "attacker@evil.com")
		req.Header.Set("X-Internal-Token", "secret")

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if rec.Header().Get("X-Seen-Path") != "/login" {
			t.Errorf("expected /login, got %q", rec.Header().Get("X-Seen-Path"))
		}
		if rec.Header().Get("X-Seen-User-ID") != "" || rec.Header().Get("X-Seen-User-Email") != "" || rec.Header().Get("X-Seen-Internal-Token") != "" {
			t.Errorf("expected forged headers to be stripped, got uid=%q email=%q tok=%q",
				rec.Header().Get("X-Seen-User-ID"), rec.Header().Get("X-Seen-User-Email"), rec.Header().Get("X-Seen-Internal-Token"))
		}
		if rec.Header().Get("X-Request-ID") == "" || rec.Header().Get("X-Seen-Request-ID") == "" {
			t.Errorf("expected X-Request-ID to be generated and forwarded")
		}
	})

	t.Run("replaces forged headers with session identity and strips cookie on expense route", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/expenses", nil)
		req.Header.Set("X-User-ID", "attacker")
		req.Header.Set("X-User-Email", "attacker@evil.com")
		req.Header.Set("X-Internal-Token", "secret")
		req.AddCookie(&http.Cookie{Name: "session_id", Value: "valid-sess"})

		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if rec.Header().Get("X-Seen-Path") != "/expenses" {
			t.Errorf("expected /expenses, got %q", rec.Header().Get("X-Seen-Path"))
		}
		if rec.Header().Get("X-Seen-User-ID") != "real-user-123" {
			t.Errorf("expected real-user-123, got %q", rec.Header().Get("X-Seen-User-ID"))
		}
		if rec.Header().Get("X-Seen-User-Email") != "real@example.com" {
			t.Errorf("expected real@example.com, got %q", rec.Header().Get("X-Seen-User-Email"))
		}
		if rec.Header().Get("X-Seen-Cookie") != "" {
			t.Errorf("expected session cookie stripped upstream, got %q", rec.Header().Get("X-Seen-Cookie"))
		}
		if rec.Header().Get("X-Seen-Internal-Token") != "" {
			t.Errorf("expected internal token stripped upstream")
		}
	})
}

func TestGatewayBlocksInternalRoutes(t *testing.T) {
	store := &fakeSessionStore{
		sessions: map[string]*SessionData{
			"valid-sess": {UserID: "user-1", Email: "user@example.com"},
		},
	}
	cfg := config.Config{RateLimitAuthPerMin: 100, RateLimitAPIPerMin: 100, UpstreamTimeout: 5 * time.Second}
	handler, _, _ := newTestGateway(t, store, &fakeLimiter{}, cfg)

	paths := []string{
		"/internal/settings",
		"/api/internal/settings",
		"/api/v1/internal/settings",
		"/auth/internal/users/resolve",
		"/api/auth/internal/users/resolve",
		"/api/v1/auth/internal/users/resolve",
		"/api/../internal/settings",
	}

	for _, p := range paths {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.AddCookie(&http.Cookie{Name: "session_id", Value: "valid-sess"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("path %q: expected 403 Forbidden, got %d", p, rec.Code)
		}
	}
}

func TestGatewayAuthRequired(t *testing.T) {
	store := &fakeSessionStore{sessions: map[string]*SessionData{}}
	cfg := config.Config{RateLimitAuthPerMin: 100, RateLimitAPIPerMin: 100, UpstreamTimeout: 5 * time.Second}
	handler, _, _ := newTestGateway(t, store, &fakeLimiter{}, cfg)

	for _, p := range []string{"/expenses", "/api/expenses/public/1", "/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated path %q: expected 401, got %d", p, rec.Code)
		}
	}
}

func TestGatewayRateLimiting(t *testing.T) {
	store := &fakeSessionStore{}
	cfg := config.Config{RateLimitAuthPerMin: 2, RateLimitAPIPerMin: 10, UpstreamTimeout: 5 * time.Second}
	handler, _, _ := newTestGateway(t, store, &fakeLimiter{}, cfg)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "192.0.2.10:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: expected 200, got %d", i+1, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 3rd request, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("expected Retry-After header on 429 response")
	}
}

func TestGatewayHealth(t *testing.T) {
	cfg := config.Config{RateLimitAuthPerMin: 10, RateLimitAPIPerMin: 10, UpstreamTimeout: 5 * time.Second}

	healthyStore := &fakeSessionStore{}
	h1, _, _ := newTestGateway(t, healthyStore, &fakeLimiter{}, cfg)
	rec1 := httptest.NewRecorder()
	h1.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec1.Code != http.StatusOK {
		t.Errorf("expected 200 when redis healthy, got %d", rec1.Code)
	}

	unhealthyStore := &fakeSessionStore{pingErr: errors.New("redis down")}
	h2, _, _ := newTestGateway(t, unhealthyStore, &fakeLimiter{}, cfg)
	rec2 := httptest.NewRecorder()
	h2.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec2.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when redis down, got %d", rec2.Code)
	}
}
