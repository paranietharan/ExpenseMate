package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

type SeedUser struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func SeedAdmin(ctx context.Context, db *sql.DB, adminName, adminEmail, adminPassword string, logger *slog.Logger) error {
	if strings.TrimSpace(adminEmail) == "" || adminPassword == "" {
		if logger != nil {
			logger.Info("admin seeding bypassed: credentials not configured")
		}
		return nil
	}

	name := strings.TrimSpace(adminName)
	if name == "" {
		name = "Administrator"
	}

	return seedUser(ctx, db, SeedUser{
		Name:     name,
		Email:    adminEmail,
		Password: adminPassword,
		Role:     "admin",
	}, logger)
}

func SeedUsers(ctx context.Context, db *sql.DB, rawJSON string, logger *slog.Logger) error {
	rawJSON = strings.TrimSpace(rawJSON)
	if rawJSON == "" {
		if logger != nil {
			logger.Info("user seeding skipped: SEED_USERS not configured")
		}
		return nil
	}

	var users []SeedUser
	if err := json.Unmarshal([]byte(rawJSON), &users); err != nil {
		return fmt.Errorf("failed to parse SEED_USERS JSON: %w", err)
	}

	for i, u := range users {
		role := strings.TrimSpace(strings.ToLower(u.Role))
		if role == "" {
			role = "user"
		}
		u.Role = role

		if err := seedUser(ctx, db, u, logger); err != nil {
			return fmt.Errorf("seed user index %d (%s): %w", i, u.Email, err)
		}
	}

	return nil
}

func seedUser(ctx context.Context, db *sql.DB, u SeedUser, logger *slog.Logger) error {
	email := strings.TrimSpace(strings.ToLower(u.Email))
	name := strings.TrimSpace(u.Name)
	role := strings.TrimSpace(strings.ToLower(u.Role))

	if email == "" {
		return fmt.Errorf("email is required")
	}
	if len(u.Password) < 8 {
		return fmt.Errorf("password must be at least 8 characters")
	}
	if role != "user" && role != "admin" {
		return fmt.Errorf("unsupported role %q (must be 'user' or 'admin')", role)
	}

	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists); err != nil {
		return fmt.Errorf("failed to check user existence: %w", err)
	}
	if exists {
		return nil
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(u.Password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	if _, err := db.ExecContext(ctx, `
		INSERT INTO users (email, password_hash, role, is_verified, name)
		VALUES ($1, $2, $3, TRUE, $4)
	`, email, string(hashedPassword), role, name); err != nil {
		return fmt.Errorf("failed to insert seeded user: %w", err)
	}

	if logger != nil {
		logger.Info("seeded user", "email", email, "role", role, "name", name)
	}
	return nil
}
