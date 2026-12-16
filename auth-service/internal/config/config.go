package config

import (
	"log/slog"
	"os"

	"github.com/joho/godotenv"
)

const (
	defaultDevTOTPKey       = "dev-only-insecure-totp-key-change-me"
	defaultDevInternalToken = "dev-only-internal-token-change-me"
)

type Config struct {
	Port string

	// PostgreSQL config
	DBHost     string
	DBPort     string
	DBUser     string
	DBPassword string
	DBName     string
	DBSSLMode  string

	// Redis config
	RedisHost     string
	RedisPort     string
	RedisPassword string

	// Seeding config
	AdminName     string
	AdminEmail    string
	AdminPassword string
	SeedUsersJSON string

	// Security / Cookie / MFA config
	PrintMFACodes     bool
	CookieSecure      bool
	TOTPEncryptionKey string
	InternalAPIToken  string

	// RabbitMQ config
	RabbitMQHost     string
	RabbitMQPort     string
	RabbitMQUser     string
	RabbitMQPassword string
	RabbitMQExchange string
}

func Load(logger *slog.Logger) Config {
	_ = godotenv.Load(".env")

	printMFA := getenv(logger, "PRINT_MFA_CODES_TO_CONSOLE", "false") == "true"
	cookieSecure := getenv(logger, "COOKIE_SECURE", "false") == "true"

	totpKey := getenv(logger, "TOTP_ENCRYPTION_KEY", defaultDevTOTPKey)
	if totpKey == defaultDevTOTPKey && logger != nil {
		logger.Warn("using default development TOTP_ENCRYPTION_KEY; set a strong secret in production")
	}

	internalToken := getenv(logger, "INTERNAL_API_TOKEN", defaultDevInternalToken)
	if internalToken == defaultDevInternalToken && logger != nil {
		logger.Warn("using default development INTERNAL_API_TOKEN; set a strong secret in production")
	}

	return Config{
		Port:              getenv(logger, "PORT", "8081"),
		DBHost:            getenv(logger, "DB_HOST", "localhost"),
		DBPort:            getenv(logger, "DB_PORT", "5432"),
		DBUser:            getenv(logger, "DB_USER", "postgres"),
		DBPassword:        getenv(logger, "DB_PASSWORD", "password"),
		DBName:            getenv(logger, "DB_NAME", "postgres"),
		DBSSLMode:         getenv(logger, "DB_SSLMODE", "disable"),
		RedisHost:         getenv(logger, "REDIS_HOST", "localhost"),
		RedisPort:         getenv(logger, "REDIS_PORT", "6379"),
		RedisPassword:     getenv(logger, "REDIS_PASSWORD", ""),
		AdminName:         getenv(logger, "ADMIN_NAME", "Paranietharan"),
		AdminEmail:        getenv(logger, "ADMIN_EMAIL", "paranietharan.admin@expensemate.com"),
		AdminPassword:     getenv(logger, "ADMIN_PASSWORD", "adminpassword"),
		SeedUsersJSON:     os.Getenv("SEED_USERS"),
		PrintMFACodes:     printMFA,
		CookieSecure:      cookieSecure,
		TOTPEncryptionKey: totpKey,
		InternalAPIToken:  internalToken,
		RabbitMQHost:      getenv(logger, "RABBITMQ_HOST", "127.0.0.1"),
		RabbitMQPort:      getenv(logger, "RABBITMQ_PORT", "5672"),
		RabbitMQUser:      getenv(logger, "RABBITMQ_USER", "admin"),
		RabbitMQPassword:  getenv(logger, "RABBITMQ_PASSWORD", "RabbitMQPassword@1234"),
		RabbitMQExchange:  getenv(logger, "RABBITMQ_EXCHANGE", "expensemate.events"),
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
