package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
)

const usage = "usage: migrate <up|down|down-to <version>|status|version|verify-audit>"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	direction := os.Args[1]
	var downToTarget int64
	switch direction {
	case "up", "down", "status", "version", "verify-audit":
		if len(os.Args) != 2 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
	case "down-to":
		if len(os.Args) != 3 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		target, err := strconv.ParseInt(os.Args[2], 10, 64)
		if err != nil || target < 0 {
			fmt.Fprintf(os.Stderr, "invalid down-to version %q: expected a non-negative integer\n", os.Args[2])
			os.Exit(2)
		}
		downToTarget = target
	default:
		fmt.Fprintln(os.Stderr, usage)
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
	// down-to additionally re-validates current->target against the live
	// schema inside MigrateDownTo (production down-to 0 always refused).
	override := os.Getenv(database.AllowProductionMigrateDownEnv)
	if direction == "down" || direction == "down-to" {
		if err := database.CheckMigrateDown(cfg.AppEnv, override); err != nil {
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

	switch direction {
	case "verify-audit":
		rep, err := audit.VerifyChain(ctx, pool)
		if err != nil {
			logger.Error("audit chain verification failed", "error", err)
			os.Exit(1)
		}
		fmt.Printf("AUDIT_CHAIN total=%d v2=%d v1=%d legacy=%d broken_id=%d\n",
			rep.Total, rep.V2, rep.V1, rep.Legacy, rep.BrokenID)
		if rep.BrokenID != 0 {
			logger.Error("audit chain broken", "row_id", rep.BrokenID, "reason", rep.Reason)
			os.Exit(1)
		}
		if rep.Legacy > 0 {
			logger.Warn("audit chain contains legacy marker rows not bound to content; migration 00011 rebinds them", "legacy", rep.Legacy)
		}
		return
	case "version":
		// Machine-readable for deploy/rollback/backup scripts.
		v, err := database.SchemaVersion(ctx, pool)
		if err != nil {
			logger.Error("read schema version failed", "error", err)
			os.Exit(1)
		}
		fmt.Printf("SCHEMA_VERSION=%d\n", v)
		return
	case "down-to":
		before, err := database.SchemaVersion(ctx, pool)
		if err != nil {
			logger.Error("read schema version failed", "error", err)
			os.Exit(1)
		}
		if err := database.MigrateDownTo(ctx, pool, cfg.AppEnv, override, downToTarget); err != nil {
			logger.Error("migration down-to failed", "from", before, "to", downToTarget, "error", err)
			os.Exit(1)
		}
		after, err := database.SchemaVersion(ctx, pool)
		if err != nil || after != downToTarget {
			logger.Error("migration down-to did not reach target", "from", before, "to", downToTarget, "actual", after, "error", err)
			os.Exit(1)
		}
		fmt.Printf("SCHEMA_VERSION=%d\n", after)
		logger.Info("migration completed", "direction", direction, "from", before, "to", after)
		return
	}

	if err := database.Migrate(ctx, pool, direction); err != nil {
		logger.Error("migration failed", "direction", direction, "error", err)
		os.Exit(1)
	}

	logger.Info("migration completed", "direction", direction)
}
