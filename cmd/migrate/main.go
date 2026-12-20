package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: migrate <up|down|status>")
		os.Exit(2)
	}
	direction := os.Args[1]
	switch direction {
	case "up", "down", "status":
	default:
		fmt.Fprintln(os.Stderr, "usage: migrate <up|down|status>")
		os.Exit(2)
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	// Schema rollback guard: refuse production down migrations before
	// connecting, unless the explicit override token is present.
	// rollback.sh sets it only after exact confirmation + verified backup.
	if direction == "down" {
		if err := database.CheckMigrateDown(cfg.AppEnv, os.Getenv(database.AllowProductionMigrateDownEnv)); err != nil {
			slog.Error("migrate down refused", "error", err)
			os.Exit(1)
		}
	}

	logger := cfg.NewLogger()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := database.Migrate(ctx, pool, direction); err != nil {
		logger.Error("migration failed", "direction", direction, "error", err)
		os.Exit(1)
	}

	logger.Info("migration completed", "direction", direction)
}
