package config

import (
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Port                string
	AuthServiceURL      string
	ExpenseServiceURL   string
	RedisHost           string
	RedisPort           string
	RedisPassword       string
	RateLimitAuthPerMin int
	RateLimitAPIPerMin  int
	UpstreamTimeout     time.Duration
}

func Load(logger *slog.Logger) Config {
	_ = godotenv.Load(".env")

	port := os.Getenv("PORT")
	if port == "" {
		port = os.Getenv("GATEWAY_PORT")
	}
	if port == "" {
		port = "8080"
	}

	return Config{
		Port:                port,
		AuthServiceURL:      getenv(logger, "AUTH_SERVICE_URL", "http://localhost:8081"),
		ExpenseServiceURL:   getenv(logger, "EXPENSE_SERVICE_URL", "http://localhost:8082"),
		RedisHost:           getenv(logger, "REDIS_HOST", "localhost"),
		RedisPort:           getenv(logger, "REDIS_PORT", "6379"),
		RedisPassword:       getenv(logger, "REDIS_PASSWORD", ""),
		RateLimitAuthPerMin: getenvInt(logger, "RATE_LIMIT_AUTH_PER_MIN", 20),
		RateLimitAPIPerMin:  getenvInt(logger, "RATE_LIMIT_API_PER_MIN", 120),
		UpstreamTimeout:     time.Duration(getenvInt(logger, "UPSTREAM_TIMEOUT_SECONDS", 15)) * time.Second,
	}
}

func getenv(logger *slog.Logger, key, def string) string {
	val := os.Getenv(key)
	if val == "" {
		if logger != nil {
			logger.Warn("missing environment variable, using default", "key", key)
		}
		return def
	}
	return val
}

func getenvInt(logger *slog.Logger, key string, def int) int {
	val := os.Getenv(key)
	if val == "" {
		return def
	}
	parsed, err := strconv.Atoi(val)
	if err != nil || parsed <= 0 {
		if logger != nil {
			logger.Warn("invalid integer environment variable, using default", "key", key, "value", val, "default", def)
		}
		return def
	}
	return parsed
}
