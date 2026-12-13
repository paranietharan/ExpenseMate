package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"notification-service/internal/config"
	"notification-service/internal/consumer"
	"notification-service/internal/mailer"
	"notification-service/internal/settings"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	logger.Info("starting notification-service")
	cfg := config.Load(logger)

	templates, err := mailer.LoadTemplates(cfg.TemplatesDir)
	if err != nil {
		logger.Error("failed to load email templates", "dir", cfg.TemplatesDir, "error", err)
		os.Exit(1)
	}

	var sender mailer.Sender
	if cfg.SMTPHost != "" && cfg.SMTPHost != "none" {
		logger.Info("SMTP dispatch enabled",
			"host", cfg.SMTPHost,
			"port", cfg.SMTPPort,
			"from", cfg.SMTPFrom,
			"auth_enabled", cfg.SMTPUser != "" && cfg.SMTPPass != "",
		)
		sender = &mailer.SMTPSender{
			Host: cfg.SMTPHost,
			Port: cfg.SMTPPort,
			User: cfg.SMTPUser,
			Pass: cfg.SMTPPass,
			From: cfg.SMTPFrom,
		}
	} else {
		logger.Info("SMTP dispatch disabled; using local outbox previews", "outbox_dir", cfg.OutboxDir)
		sender = &mailer.OutboxSender{
			OutboxDir: cfg.OutboxDir,
			Logger:    logger,
		}
	}

	settingsClient := settings.NewHTTPClient(cfg.ExpenseServiceURL, cfg.InternalAPIToken, logger)
	processor := &consumer.Processor{
		Templates:   templates,
		Sender:      sender,
		Settings:    settingsClient,
		MaxRetries:  cfg.MaxRetries,
		BaseBackoff: 500 * time.Millisecond,
		Logger:      logger,
	}

	rmqConsumer := consumer.NewConsumer(cfg, processor, logger)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if rmqConsumer.IsConnected() {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `{"status":"UP","rabbitmq":"OK"}`)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, `{"status":"DOWN","rabbitmq":"DOWN"}`)
	})

	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%s", cfg.Port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("notification-service health server listening", "port", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("health HTTP server failed", "error", err)
		}
	}()

	rmqConsumer.Run(sigCtx)

	logger.Info("shutdown signal received, stopping health server")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	logger.Info("notification-service stopped")
}
