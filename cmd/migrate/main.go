package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/buildinfo"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
)

const usage = "usage: migrate <up|down|down-to <version>|status|version|expected|compat|verify-audit|audit-checkpoint>"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	direction := os.Args[1]
	var downToTarget int64
	switch direction {
	case "up", "down", "status", "version", "expected", "compat", "verify-audit", "audit-checkpoint":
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

	if direction == "expected" {
		// Identity + schema expectation of THIS binary, without touching
		// config or the database: rollback/restore preflight uses it to
		// refuse an incompatible binary before anything is stopped.
		fmt.Printf("BINARY_VERSION=%s\n", buildinfo.Version)
		fmt.Printf("EXPECTED_SCHEMA=%d\n", database.ExpectedSchemaVersion())
		return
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
	timeout := 60 * time.Second
	if direction == "up" || direction == "down" || direction == "down-to" {
		timeout = 30 * time.Minute
	}
	if raw := os.Getenv("MIGRATE_TIMEOUT_SECONDS"); raw != "" {
		secs, err := strconv.Atoi(raw)
		if err != nil || secs <= 0 {
			logger.Error("invalid MIGRATE_TIMEOUT_SECONDS", "value", raw)
			os.Exit(2)
		}
		timeout = time.Duration(secs) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	switch direction {
	case "compat":
		// Exit 0 only when the live schema is exactly what this binary
		// expects. Scripts gate rollback/restore completion on this.
		live, err := database.SchemaVersion(ctx, pool)
		if err != nil {
			logger.Error("read schema version failed", "error", err)
			os.Exit(1)
		}
		expected := database.ExpectedSchemaVersion()
		fmt.Printf("SCHEMA_VERSION=%d\nEXPECTED_SCHEMA=%d\nBINARY_VERSION=%s\n", live, expected, buildinfo.Version)
		if live != expected {
			logger.Error("schema incompatible with this binary", "live", live, "expected", expected)
			os.Exit(1)
		}
		return
	case "audit-checkpoint":
		cp, err := audit.LatestCheckpoint(ctx, pool)
		if err != nil {
			logger.Error("read audit checkpoint failed", "error", err)
			os.Exit(1)
		}
		if err := json.NewEncoder(os.Stdout).Encode(cp); err != nil {
			logger.Error("encode audit checkpoint failed", "error", err)
			os.Exit(1)
		}
		return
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
