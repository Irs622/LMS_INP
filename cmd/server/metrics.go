package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5/pgxpool"
)

// metricsInterval is short enough to show a class-sized burst and long
// enough to add only a few hundred log lines a day.
const metricsInterval = 5 * time.Minute

// poolCounters are the pool totals since startup; two readings give the
// activity in between.
type poolCounters struct {
	acquires, waits, canceled int64
	waited                    time.Duration
}

func readPoolCounters(st *pgxpool.Stat) poolCounters {
	return poolCounters{
		acquires: st.AcquireCount(),
		waits:    st.EmptyAcquireCount(),
		canceled: st.CanceledAcquireCount(),
		waited:   st.EmptyAcquireWaitTime(),
	}
}

func (c poolCounters) since(prev poolCounters) poolCounters {
	return poolCounters{
		acquires: c.acquires - prev.acquires,
		waits:    c.waits - prev.waits,
		canceled: c.canceled - prev.canceled,
		waited:   c.waited - prev.waited,
	}
}

// dbLockStats summarizes live PostgreSQL lock contention visible to the
// current database role in pg_stat_activity.
type dbLockStats struct {
	ActiveQueries    int
	WaitingLocks     int
	WaitingAdvisory  int
	LongestTxSeconds int64
}

func readDBLockStats(ctx context.Context, pool *pgxpool.Pool) (dbLockStats, error) {
	const q = `
		SELECT
			COUNT(*) FILTER (WHERE state = 'active' AND pid <> pg_backend_pid())::int,
			COUNT(*) FILTER (WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid())::int,
			COUNT(*) FILTER (WHERE wait_event_type = 'Lock' AND wait_event = 'advisory' AND pid <> pg_backend_pid())::int,
			COALESCE(EXTRACT(EPOCH FROM NOW() - MIN(xact_start) FILTER (WHERE state <> 'idle' AND pid <> pg_backend_pid())), 0)::float8
		FROM pg_stat_activity
		WHERE datname = current_database()
	`
	var st dbLockStats
	var longest float64
	if err := pool.QueryRow(ctx, q).Scan(&st.ActiveQueries, &st.WaitingLocks, &st.WaitingAdvisory, &longest); err != nil {
		return dbLockStats{}, fmt.Errorf("read db lock stats: %w", err)
	}
	if longest > 0 {
		st.LongestTxSeconds = int64(longest)
	}
	return st, nil
}

// runMetricsLoop writes the state of the database pool, lock contention,
// certificate PDF queue, and HTTP request latency percentiles to the log.
// It is log-only on purpose: nothing is exposed over HTTP.
func runMetricsLoop(ctx context.Context, pool *pgxpool.Pool, certSvc *certificate.Service, httpMetrics *web.HTTPMetrics, logger *slog.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	prev := readPoolCounters(pool.Stat())
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prev = logMetrics(ctx, pool, certSvc, httpMetrics, logger, prev)
		}
	}
}

func logMetrics(ctx context.Context, pool *pgxpool.Pool, certSvc *certificate.Service, httpMetrics *web.HTTPMetrics, logger *slog.Logger, prev poolCounters) poolCounters {
	// Read the pool first: the queries below take a connection themselves.
	st := pool.Stat()
	cur := readPoolCounters(st)
	d := cur.since(prev)
	logger.Info("database pool metrics",
		"in_use", st.AcquiredConns(), "idle", st.IdleConns(), "max", st.MaxConns(),
		"acquires", d.acquires, "waits", d.waits, "wait_ms", d.waited.Milliseconds(),
		"canceled", d.canceled)

	if httpMetrics != nil {
		hs := httpMetrics.SnapshotAndReset()
		logger.Info("http request metrics",
			"requests", hs.Total, "status_4xx", hs.Status4xx, "status_429", hs.Status429,
			"status_5xx", hs.Status5xx, "p50_ms", hs.P50Ms, "p95_ms", hs.P95Ms,
			"p99_ms", hs.P99Ms, "max_ms", hs.MaxMs)
	}

	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if locks, err := readDBLockStats(queryCtx, pool); err != nil {
		if ctx.Err() == nil {
			logger.Warn("database lock metrics failed", "error", err)
		}
	} else {
		logger.Info("database lock metrics",
			"active_queries", locks.ActiveQueries,
			"waiting_locks", locks.WaitingLocks,
			"waiting_advisory", locks.WaitingAdvisory,
			"longest_tx_seconds", locks.LongestTxSeconds)
	}

	q, err := certSvc.PDFQueueStats(queryCtx)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("certificate pdf queue metrics failed", "error", err)
		}
		return cur
	}
	logger.Info("certificate pdf queue metrics",
		"due", q.Due, "waiting", q.Waiting, "exhausted", q.Exhausted,
		"oldest_due_seconds", int64(q.OldestDue.Seconds()))
	return cur
}
