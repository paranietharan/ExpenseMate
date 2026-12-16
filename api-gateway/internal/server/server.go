package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"api-gateway/internal/config"
	"api-gateway/internal/middleware"

	"github.com/redis/go-redis/v9"
)

var ErrSessionNotFound = errors.New("session not found")

type SessionData struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

// SessionStore abstracts session lookup and health checks for testability.
type SessionStore interface {
	GetSession(ctx context.Context, sessionID string) (*SessionData, error)
	Ping(ctx context.Context) error
}

type RedisSessionStore struct {
	client *redis.Client
}

func NewRedisSessionStore(client *redis.Client) *RedisSessionStore {
	return &RedisSessionStore{client: client}
}

func (s *RedisSessionStore) GetSession(ctx context.Context, sessionID string) (*SessionData, error) {
	sessionKey := fmt.Sprintf("session:%s", sessionID)
	val, err := s.client.Get(ctx, sessionKey).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}

	var data SessionData
	if err := json.Unmarshal([]byte(val), &data); err != nil {
		return nil, fmt.Errorf("invalid session payload: %w", err)
	}
	if data.UserID == "" {
		return nil, fmt.Errorf("session missing user_id")
	}
	return &data, nil
}

func (s *RedisSessionStore) Ping(ctx context.Context) error {
	return s.client.Ping(ctx).Err()
}

type GatewayServer struct {
	AuthServiceURL    *url.URL
	ExpenseServiceURL *url.URL
	Store             SessionStore
	Limiter           middleware.Limiter
	Config            config.Config
	Logger            *slog.Logger
	authProxy         *httputil.ReverseProxy
	expenseProxy      *httputil.ReverseProxy
}

func NewGatewayServer(
	authURL, expenseURL string,
	store SessionStore,
	limiter middleware.Limiter,
	cfg config.Config,
	logger *slog.Logger,
) (*GatewayServer, error) {
	aURL, err := url.Parse(authURL)
	if err != nil {
		return nil, fmt.Errorf("invalid auth service URL: %w", err)
	}

	eURL, err := url.Parse(expenseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid expense service URL: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	upstreamTimeout := cfg.UpstreamTimeout
	if upstreamTimeout <= 0 {
		upstreamTimeout = 15 * time.Second
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: upstreamTimeout,
	}

	gateway := &GatewayServer{
		AuthServiceURL:    aURL,
		ExpenseServiceURL: eURL,
		Store:             store,
		Limiter:           limiter,
		Config:            cfg,
		Logger:            logger,
	}

	gateway.authProxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(aURL)
			pr.Out.Header.Del("X-Internal-Token")
			if reqID := pr.In.Header.Get("X-Request-ID"); reqID != "" {
				pr.Out.Header.Set("X-Request-ID", reqID)
			}
			p := pr.Out.URL.Path
			switch {
			case strings.HasPrefix(p, "/api/v1/auth"):
				p = strings.TrimPrefix(p, "/api/v1/auth")
			case strings.HasPrefix(p, "/api/auth"):
				p = strings.TrimPrefix(p, "/api/auth")
			case strings.HasPrefix(p, "/auth"):
				p = strings.TrimPrefix(p, "/auth")
			}
			if p == "" {
				p = "/"
			}
			pr.Out.URL.Path = p
			pr.Out.URL.RawPath = ""
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Error("auth service proxy error", "error", err, "request_id", r.Header.Get("X-Request-ID"))
			writeJSONError(w, http.StatusBadGateway, "Auth service is temporarily unavailable")
		},
	}

	gateway.expenseProxy = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(eURL)
			pr.Out.Header.Del("X-Internal-Token")
			if reqID := pr.In.Header.Get("X-Request-ID"); reqID != "" {
				pr.Out.Header.Set("X-Request-ID", reqID)
			}
			p := pr.Out.URL.Path
			switch {
			case strings.HasPrefix(p, "/api/v1"):
				p = strings.TrimPrefix(p, "/api/v1")
			case strings.HasPrefix(p, "/api"):
				p = strings.TrimPrefix(p, "/api")
			}
			if p == "" {
				p = "/"
			}
			pr.Out.URL.Path = p
			pr.Out.URL.RawPath = ""
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Error("expense service proxy error", "error", err, "request_id", r.Header.Get("X-Request-ID"))
			writeJSONError(w, http.StatusBadGateway, "Expense service is temporarily unavailable")
		},
	}

	return gateway, nil
}

// Handler builds the full HTTP handler chain including request IDs, header sanitization,
// internal path blocking, rate limiting, and session enforcement.
func (h *GatewayServer) Handler() http.Handler {
	mux := http.NewServeMux()

	authLimiter := middleware.RateLimitMiddleware(h.Limiter, "auth", h.Config.RateLimitAuthPerMin, time.Minute, h.Logger)
	apiLimiter := middleware.RateLimitMiddleware(h.Limiter, "api", h.Config.RateLimitAPIPerMin, time.Minute, h.Logger)

	authHandler := authLimiter(http.HandlerFunc(h.HandleAuth))
	mux.Handle("/auth/", authHandler)
	mux.Handle("/api/auth/", authHandler)
	mux.Handle("/api/v1/auth/", authHandler)

	mux.HandleFunc("GET /health", h.HandleHealth)

	expenseChain := apiLimiter(h.AuthMiddleware(http.HandlerFunc(h.HandleExpense)))
	mux.Handle("/", expenseChain)

	return h.requestIDMiddleware(h.securityHeadersMiddleware(mux))
}

func (h *GatewayServer) HandleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	w.Header().Set("Content-Type", "application/json")
	if err := h.Store.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, `{"status":"DOWN","redis":"DOWN"}`)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, `{"status":"UP","redis":"OK"}`)
}

func (h *GatewayServer) AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("session_id")
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			writeJSONError(w, http.StatusUnauthorized, "Unauthorized: Session cookie missing")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		session, err := h.Store.GetSession(ctx, cookie.Value)
		if err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				writeJSONError(w, http.StatusUnauthorized, "Unauthorized: Session expired or invalid")
				return
			}
			h.Logger.Error("session verification failed", "error", err, "request_id", r.Header.Get("X-Request-ID"))
			writeJSONError(w, http.StatusInternalServerError, "Internal server error")
			return
		}

		r.Header.Set("X-User-ID", session.UserID)
		if session.Email != "" {
			r.Header.Set("X-User-Email", session.Email)
		} else {
			r.Header.Del("X-User-Email")
		}
		r.Header.Del("Cookie")
		next.ServeHTTP(w, r)
	})
}

func (h *GatewayServer) HandleAuth(w http.ResponseWriter, r *http.Request) {
	h.authProxy.ServeHTTP(w, r)
}

func (h *GatewayServer) HandleExpense(w http.ResponseWriter, r *http.Request) {
	h.expenseProxy.ServeHTTP(w, r)
}

func (h *GatewayServer) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never trust client-supplied identity or internal service tokens.
		r.Header.Del("X-User-ID")
		r.Header.Del("X-User-Email")
		r.Header.Del("X-Internal-Token")

		if hasInternalSegment(r.URL.Path) {
			writeJSONError(w, http.StatusForbidden, "Forbidden: internal endpoints are not externally accessible")
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (h *GatewayServer) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = newRequestID()
		}
		r.Header.Set("X-Request-ID", reqID)
		w.Header().Set("X-Request-ID", reqID)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)

		h.Logger.Info("gateway request completed",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func hasInternalSegment(rawPath string) bool {
	cleaned := path.Clean("/" + rawPath)
	for _, seg := range strings.Split(cleaned, "/") {
		if strings.EqualFold(seg, "internal") {
			return true
		}
	}
	return false
}

func newRequestID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
