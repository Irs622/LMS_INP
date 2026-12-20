package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}
	logger := cfg.NewLogger()

	accounts, err := cfg.SeedAccounts()
	if err != nil {
		logger.Error("invalid seed account configuration", "error", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	for _, acc := range accounts {
		if err := seedAccount(ctx, pool, logger, acc); err != nil {
			logger.Error("failed seeding initial account", "role", acc.Role, "email", acc.Email, "error", err)
			os.Exit(1)
		}
	}
}

// verifyExistingSeedAccount fails loudly when an account with the seed
// email exists but is not the expected active account with the seed role:
// silently skipping would mask a hijacked/misconfigured admin email.
func verifyExistingSeedAccount(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, acc config.SeedAccount) (bool, error) {
	var (
		existingID int64
		category   string
		status     string
		hasRole    bool
	)
	err := pool.QueryRow(ctx, `
		SELECT u.id, u.category, u.status,
		       EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		               WHERE ur.user_id = u.id AND r.code = $2)
		FROM users u WHERE u.email = $1
	`, acc.Email, acc.Role).Scan(&existingID, &category, &status, &hasRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check existing user: %w", err)
	}
	if category != acc.Category || status != "active" || !hasRole {
		return true, fmt.Errorf("seed email %s already exists but does not match expected account (category %s want %s, status %s want active, has role %s: %v); refusing to skip silently — fix the account or the seed config",
			acc.Email, category, acc.Category, status, acc.Role, hasRole)
	}
	logger.Warn("seed account already exists and matches; password/role/status NOT modified", "role", acc.Role, "email", acc.Email, "user_id", existingID)
	return true, nil
}

func seedAccount(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, acc config.SeedAccount) error {
	exists, err := verifyExistingSeedAccount(ctx, pool, logger, acc)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	// Hash password outside the DB transaction to avoid holding connections during Argon2id work.
	passwordHash, err := auth.HashPassword(ctx, acc.Password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	var createdUserID int64
	var seeded bool
	err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
		const insertUserSQL = `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name, must_change_password)
			VALUES ($1, $2, $3, $4, 'active', $5, TRUE)
			ON CONFLICT (email) DO NOTHING
			RETURNING id
		`
		err := tx.QueryRow(ctx, insertUserSQL, acc.Email, passwordHash, acc.FullName, acc.Category, acc.OrganizationName).Scan(&createdUserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		const assignRoleSQL = `
			INSERT INTO user_roles (user_id, role_id)
			SELECT $1, id FROM roles WHERE code = $2
			ON CONFLICT (user_id, role_id) DO NOTHING
		`
		tag, err := tx.Exec(ctx, assignRoleSQL, createdUserID, acc.Role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("role %q not found; run database migrations first", acc.Role)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &createdUserID,
			Action:      "seed." + acc.Role + "_created",
			EntityType:  "user",
			EntityID:    &createdUserID,
			Metadata:    map[string]any{"role": acc.Role, "category": acc.Category},
		}); err != nil {
			return err
		}

		seeded = true
		return nil
	})
	if err != nil {
		return err
	}

	if seeded {
		logger.Info("seeded initial account (must change password at first login)", "role", acc.Role, "category", acc.Category, "email", acc.Email, "user_id", createdUserID)
		return nil
	}
	// Lost a concurrent insert race: verify the winner is the expected account.
	_, err = verifyExistingSeedAccount(ctx, pool, logger, acc)
	return err
}
