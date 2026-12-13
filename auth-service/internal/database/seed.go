package database

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"golang.org/x/crypto/bcrypt"
)

func SeedAdmin(ctx context.Context, db *sql.DB, adminEmail, adminPassword string, logger *slog.Logger) error {
	if adminEmail == "" || adminPassword == "" {
		if logger != nil {
			logger.Info("admin seeding bypassed: credentials not configured")
		}
		return nil
	}

	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, adminEmail).Scan(&exists); err != nil {
		return fmt.Errorf("failed to check admin existence: %w", err)
	}
	if exists {
		return nil
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("failed to hash admin password: %w", err)
	}

	_, err = db.ExecContext(ctx, `
		INSERT INTO users (email, password_hash, role, is_verified, name)
		VALUES ($1, $2, 'admin', TRUE, 'Administrator')
	`, adminEmail, string(hashedPassword))
	if err != nil {
		return fmt.Errorf("failed to seed admin user: %w", err)
	}

	if logger != nil {
		logger.Info("admin user seeded", "email", adminEmail)
	}
	return nil
}
