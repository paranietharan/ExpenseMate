package config

import (
	"log/slog"
	"os"

	"github.com/joho/godotenv"
)

const defaultDevInternalToken = "dev-only-internal-token-change-me"

type Config struct {
	Port             string
	DBHost           string
	DBPort           string
	DBUser           string
	DBPassword       string
	DBName           string
	DBSSLMode        string
	RabbitMQUser     string
	RabbitMQPassword string
	RabbitMQHost     string
	RabbitMQPort     string
	RabbitMQExchange string
	AuthServiceURL   string
	InternalAPIToken string
}

func Load(logger *slog.Logger) Config {
	_ = godotenv.Load(".env")

	internalToken := getenv(logger, "INTERNAL_API_TOKEN", defaultDevInternalToken)
	if internalToken == defaultDevInternalToken && logger != nil {
		logger.Warn("using default development INTERNAL_API_TOKEN; set a strong secret in production")
	}

	return Config{
		Port:             getenv(logger, "PORT", "8082"),
		DBHost:           getenv(logger, "DB_HOST", "localhost"),
		DBPort:           getenv(logger, "DB_PORT", "5433"),
		DBUser:           getenv(logger, "DB_USER", "expense_user"),
		DBPassword:       getenv(logger, "DB_PASSWORD", "ExpensePassword@1234"),
		DBName:           getenv(logger, "DB_NAME", "expense_db"),
		DBSSLMode:        getenv(logger, "DB_SSLMODE", "disable"),
		RabbitMQUser:     getenv(logger, "RABBITMQ_USER", "admin"),
		RabbitMQPassword: getenv(logger, "RABBITMQ_PASSWORD", "RabbitMQPassword@1234"),
		RabbitMQHost:     getenv(logger, "RABBITMQ_HOST", "127.0.0.1"),
		RabbitMQPort:     getenv(logger, "RABBITMQ_PORT", "5672"),
		RabbitMQExchange: getenv(logger, "RABBITMQ_EXCHANGE", "expensemate.events"),
		AuthServiceURL:   getenv(logger, "AUTH_SERVICE_URL", "http://localhost:8081"),
		InternalAPIToken: internalToken,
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
