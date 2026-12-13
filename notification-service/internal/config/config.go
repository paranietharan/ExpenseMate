package config

import (
	"log/slog"
	"os"
	"strconv"

	"github.com/joho/godotenv"
)

const defaultDevInternalToken = "dev-only-internal-token-change-me"

type Config struct {
	Port              string
	RabbitMQUser      string
	RabbitMQPassword  string
	RabbitMQHost      string
	RabbitMQPort      string
	RabbitMQExchange  string
	RabbitMQQueue     string
	RabbitMQDLX       string
	RabbitMQDLQ       string
	PrefetchCount     int
	MaxRetries        int
	ExpenseServiceURL string
	InternalAPIToken  string
	SMTPHost          string
	SMTPPort          string
	SMTPUser          string
	SMTPPass          string
	SMTPFrom          string
	TemplatesDir      string
	OutboxDir         string
}

func Load(logger *slog.Logger) Config {
	_ = godotenv.Load(".env")

	smtpUser := os.Getenv("SMTP_USER")
	smtpPass := os.Getenv("SMTP_PASS")
	smtpFrom := os.Getenv("SMTP_FROM")
	if smtpFrom == "" {
		if smtpUser != "" {
			smtpFrom = smtpUser
		} else {
			smtpFrom = "no-reply@expensemate.com"
		}
	}

	internalToken := getenv(logger, "INTERNAL_API_TOKEN", defaultDevInternalToken)
	if internalToken == defaultDevInternalToken && logger != nil {
		logger.Warn("using default development INTERNAL_API_TOKEN; set a strong secret in production")
	}

	return Config{
		Port:              getenv(logger, "PORT", "8083"),
		RabbitMQUser:      getenv(logger, "RABBITMQ_USER", "admin"),
		RabbitMQPassword:  getenv(logger, "RABBITMQ_PASSWORD", "RabbitMQPassword@1234"),
		RabbitMQHost:      getenv(logger, "RABBITMQ_HOST", "127.0.0.1"),
		RabbitMQPort:      getenv(logger, "RABBITMQ_PORT", "5672"),
		RabbitMQExchange:  getenv(logger, "RABBITMQ_EXCHANGE", "expensemate.events"),
		RabbitMQQueue:     getenv(logger, "RABBITMQ_QUEUE", "notifications.queue"),
		RabbitMQDLX:       getenv(logger, "RABBITMQ_DLX", "expensemate.dlx"),
		RabbitMQDLQ:       getenv(logger, "RABBITMQ_DLQ", "notifications.dlq"),
		PrefetchCount:     getenvInt(logger, "RABBITMQ_PREFETCH", 10),
		MaxRetries:        getenvInt(logger, "NOTIFICATION_MAX_RETRIES", 3),
		ExpenseServiceURL: getenv(logger, "EXPENSE_SERVICE_URL", "http://127.0.0.1:8082"),
		InternalAPIToken:  internalToken,
		SMTPHost:          getenv(logger, "SMTP_HOST", "smtp.gmail.com"),
		SMTPPort:          getenv(logger, "SMTP_PORT", "587"),
		SMTPUser:          smtpUser,
		SMTPPass:          smtpPass,
		SMTPFrom:          smtpFrom,
		TemplatesDir:      getenv(logger, "TEMPLATES_DIR", "templates"),
		OutboxDir:         getenv(logger, "OUTBOX_DIR", "outbox"),
	}
}

func getenv(logger *slog.Logger, key, def string) string {
	val := os.Getenv(key)
	if val == "" {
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
