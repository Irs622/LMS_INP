package database

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/migrations"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// Connect initializes a pgxpool.Pool with default single-VPS limits (10 max, 2 min) and verifies connectivity.
func Connect(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	return ConnectWithPoolConfig(ctx, databaseURL, 10, 2)
}

// ConnectWithPoolConfig initializes a pgxpool.Pool with explicit max/min connection limits and verifies connectivity.
func ConnectWithPoolConfig(ctx context.Context, databaseURL string, maxConns, minConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if maxConns <= 0 {
		maxConns = 10
	}
	if minConns < 0 {
		minConns = 0
	}
	if minConns > maxConns {
		minConns = maxConns
	}

	cfg.MaxConns = maxConns
	cfg.MinConns = minConns
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}

	// Retry initial ping with bounded backoff so a delayed PostgreSQL startup
	// during host reboot does not exhaust systemd restart limits.
	backoffs := []time.Duration{0, 1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	var lastErr error
	for _, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				pool.Close()
				return nil, fmt.Errorf("ping database canceled: %w", ctx.Err())
			case <-timer.C:
			}
		}
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		lastErr = err
	}
	pool.Close()
	return nil, fmt.Errorf("ping database: %w", lastErr)
}

// WithTx runs fn inside a database transaction, rolling back on error or panic.
//
// The audit chain advisory lock is acquired FIRST, before fn takes any row
// lock. This establishes one global lock order (chain lock -> row locks)
// for every transaction that writes audit entries.
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return runTx(ctx, pool, true, fn)
}

// WithNonAuditTx runs fn inside a database transaction WITHOUT acquiring the
// global audit chain advisory lock (issue #24). Use this ONLY for high-frequency
// write paths that never write to audit_logs (such as quiz autosave drafts),
// while still following canonical row lock ordering. Any attempt to call
// audit.Write or audit.AcquireChainLock inside fn fails immediately with
// audit.ErrWriteForbiddenInNonAuditTx so lock-order inversions cannot slip in.
func WithNonAuditTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return runTx(ctx, pool, false, fn)
}

type nonAuditTx struct {
	pgx.Tx
}

func (nonAuditTx) NonAuditTx() bool { return true }

func runTx(ctx context.Context, pool *pgxpool.Pool, withAuditLock bool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if withAuditLock {
		if err := audit.AcquireChainLock(ctx, tx); err != nil {
			_ = tx.Rollback(context.Background())
			return err
		}
	} else {
		tx = nonAuditTx{Tx: tx}
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(context.Background())
			panic(p)
		}
	}()

	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(context.Background()); rbErr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", err, rbErr)
		}
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// IsUniqueViolation reports whether err is a PostgreSQL unique_violation (23505).
func IsUniqueViolation(err error) bool {
	return hasSQLState(err, "23505")
}

// IsForeignKeyViolation reports whether err is a PostgreSQL
// foreign_key_violation (23503) or restrict_violation (23001, raised by
// ON DELETE RESTRICT).
func IsForeignKeyViolation(err error) bool {
	return hasSQLState(err, "23503") || hasSQLState(err, "23001")
}

func hasSQLState(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// SchemaVersion returns the current Goose schema version (0 = none applied).
func SchemaVersion(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return 0, fmt.Errorf("set goose dialect: %w", err)
	}
	return goose.GetDBVersionContext(ctx, db)
}

// MigrateDownTo rolls the schema back to exactly target (goose DownTo).
// The caller must have validated the move with CheckMigrateDownTo against
// the live SchemaVersion; this re-checks immediately before running so a
// schema that moved since the check cannot be rolled past the target.
func MigrateDownTo(ctx context.Context, pool *pgxpool.Pool, appEnv, override string, target int64) error {
	current, err := SchemaVersion(ctx, pool)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if err := CheckMigrateDownTo(appEnv, override, current, target); err != nil {
		return err
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}
	return goose.DownToContext(ctx, db, ".", target)
}

// Migrate executes Goose embedded SQL migrations ("up", "down", or "status").
func Migrate(ctx context.Context, pool *pgxpool.Pool, direction string) error {
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}

	switch direction {
	case "up":
		if err := PreflightMigrations(ctx, pool); err != nil {
			return err
		}
		return goose.UpContext(ctx, db, ".")
	case "down":
		return goose.DownContext(ctx, db, ".")
	case "status":
		return goose.StatusContext(ctx, db, ".")
	default:
		return fmt.Errorf("unsupported migration direction %q: expected up, down, or status", direction)
	}
}

// ExpectedSchemaVersion returns the newest migration version embedded in
// this binary. A binary is only compatible with a database whose live
// schema version equals this value: migrations here are not all
// backward-compatible (00007 session CSRF, 00008 token hashes, 00011 audit
// constraints), so "close enough" schemas must fail the deep health check
// instead of serving traffic with a broken write path.
func ExpectedSchemaVersion() int64 {
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return 0
	}
	var versions []int64
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		num, _, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(num, 10, 64)
		if err == nil && v > 0 {
			versions = append(versions, v)
		}
	}
	if len(versions) == 0 {
		return 0
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })
	return versions[len(versions)-1]
}

// HealthProbe is the deep database check behind /healthz: ping, live schema
// version, and a rolled-back write transaction proving the basic write path
// (table present, INSERT privilege, transaction machinery) actually works.
// It returns the live schema version; err != nil means degraded.
func HealthProbe(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	if err := pool.Ping(ctx); err != nil {
		return 0, fmt.Errorf("ping: %w", err)
	}
	var live int64
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(version_id),0) FROM goose_db_version WHERE is_applied`).Scan(&live)
	if err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return live, fmt.Errorf("begin write probe: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx,
		`INSERT INTO system_settings (key, value, description)
		 VALUES ('__healthz_write_probe__', '1', 'healthz write probe (rolled back)')
		 ON CONFLICT (key) DO NOTHING`); err != nil {
		return live, fmt.Errorf("write probe: %w", err)
	}
	return live, nil
}
