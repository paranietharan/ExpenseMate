package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"expense-service/internal/authclient"
	"expense-service/internal/config"
	"expense-service/internal/database"
	"expense-service/internal/handler"
	"expense-service/internal/rabbitmq"
	"expense-service/internal/repository"
	"expense-service/internal/service"
)

func main() {
	migrateUp := flag.Bool("migrate-up", false, "run database up migrations and exit")
	migrateDown := flag.Bool("migrate-down", false, "revert database migrations and exit")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	logger.Info("starting expense-service")
	cfg := config.Load(logger)

	ctx := context.Background()
	dbConn, err := database.InitDB(ctx, cfg.DBHost, cfg.DBPort, cfg.DBUser, cfg.DBPassword, cfg.DBName, cfg.DBSSLMode)
	if err != nil {
		logger.Error("postgresql connection error", "error", err)
		os.Exit(1)
	}
	defer dbConn.Close()

	if *migrateUp || *migrateDown {
		cliCtx, cliCancel := context.WithTimeout(ctx, 30*time.Second)
		defer cliCancel()

		if *migrateDown {
			if err := database.MigrateDown(cliCtx, dbConn, logger); err != nil {
				logger.Error("database migrate-down failed", "error", err)
				os.Exit(1)
			}
		}
		if *migrateUp {
			if err := database.Migrate(cliCtx, dbConn, logger); err != nil {
				logger.Error("database migrate-up failed", "error", err)
				os.Exit(1)
			}
		}
		return
	}

	migCtx, migCancel := context.WithTimeout(ctx, 30*time.Second)
	if err := database.Migrate(migCtx, dbConn, logger); err != nil {
		migCancel()
		logger.Error("database migration failed", "error", err)
		os.Exit(1)
	}
	migCancel()

	var pub rabbitmq.EventPublisher
	rmqPub, err := rabbitmq.NewRabbitMQPublisher(
		cfg.RabbitMQUser,
		cfg.RabbitMQPassword,
		cfg.RabbitMQHost,
		cfg.RabbitMQPort,
		cfg.RabbitMQExchange,
		logger,
	)
	if err != nil {
		logger.Warn("failed to connect to RabbitMQ; running without async publisher", "error", err)
	} else {
		pub = rmqPub
		logger.Info("rabbitmq publisher established", "exchange", cfg.RabbitMQExchange)
	}

	repo := repository.NewPostgresExpenseRepo(dbConn)
	resolver := authclient.NewHTTPAuthClient(cfg.AuthServiceURL, cfg.InternalAPIToken)
	svc := service.NewExpenseService(repo, resolver, pub, logger)
	h := handler.NewExpenseHandler(svc, cfg.InternalAPIToken, logger)

	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%s", cfg.Port),
		Handler:           h.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("expense-service listening", "port", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("expense-service server error", "error", err)
			os.Exit(1)
		}
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("HTTP graceful shutdown error", "error", err)
		}
		if pub != nil {
			if err := pub.Close(shutdownCtx); err != nil {
				logger.Error("RabbitMQ publisher close error", "error", err)
			}
		}
		logger.Info("expense-service stopped")
	}
}
