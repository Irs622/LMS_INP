package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"

	"github.com/jackc/pgx/v5"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}
	logger := cfg.NewLogger()

	if cfg.SeedAdminEmail == "" || cfg.SeedAdminName == "" || cfg.SeedAdminPassword == "" {
		logger.Error("SEED_ADMIN_EMAIL, SEED_ADMIN_NAME, and SEED_ADMIN_PASSWORD are required")
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	var existingID int64
	err = pool.QueryRow(ctx, `SELECT id FROM users WHERE email = $1`, cfg.SeedAdminEmail).Scan(&existingID)
	if err == nil {
		logger.Info("super_admin already exists; seed is a no-op", "email", cfg.SeedAdminEmail, "user_id", existingID)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		logger.Error("failed checking existing super_admin", "error", err)
		os.Exit(1)
	}

	// Hash password outside the DB transaction to avoid holding connections during Argon2id work.
	passwordHash, err := auth.HashPassword(ctx, cfg.SeedAdminPassword)
	if err != nil {
		logger.Error("failed to hash seed admin password", "error", err)
		os.Exit(1)
	}

	var createdUserID int64
	var seeded bool
	err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
		const insertUserSQL = `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name, must_change_password)
			VALUES ($1, $2, $3, 'internal', 'active', 'PT Inpartner Optima Integra', FALSE)
			ON CONFLICT (email) DO NOTHING
			RETURNING id
		`
		err := tx.QueryRow(ctx, insertUserSQL, cfg.SeedAdminEmail, passwordHash, cfg.SeedAdminName).Scan(&createdUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		const assignRoleSQL = `
			INSERT INTO user_roles (user_id, role_id)
			SELECT $1, id FROM roles WHERE code = 'super_admin'
			ON CONFLICT (user_id, role_id) DO NOTHING
		`
		tag, err := tx.Exec(ctx, assignRoleSQL, createdUserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errors.New("super_admin role not found; run database migrations first")
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &createdUserID,
			Action:      "seed.super_admin_created",
			EntityType:  "user",
			EntityID:    &createdUserID,
			Metadata:    map[string]any{"email": cfg.SeedAdminEmail},
		}); err != nil {
			return err
		}

		seeded = true
		return nil
	})
	if err != nil {
		logger.Error("failed seeding initial super_admin", "error", err)
		os.Exit(1)
	}

	if seeded {
		logger.Info("seeded initial super_admin", "email", cfg.SeedAdminEmail, "user_id", createdUserID)
	} else {
		logger.Info("super_admin already exists; seed is a no-op", "email", cfg.SeedAdminEmail)
	}
}
