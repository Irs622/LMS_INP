package main

import (
	"context"
	"log/slog"
	"time"

	"inpartner-lms/internal/certificate"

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

// runMetricsLoop writes the state of the database pool and the certificate
// PDF queue to the log. It is log-only on purpose: nothing is exposed over
// HTTP.
func runMetricsLoop(ctx context.Context, pool *pgxpool.Pool, certSvc *certificate.Service, logger *slog.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	prev := readPoolCounters(pool.Stat())
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prev = logMetrics(ctx, pool, certSvc, logger, prev)
		}
	}
}

func logMetrics(ctx context.Context, pool *pgxpool.Pool, certSvc *certificate.Service, logger *slog.Logger, prev poolCounters) poolCounters {
	// Read the pool first: the queue query below takes a connection itself.
	st := pool.Stat()
	cur := readPoolCounters(st)
	d := cur.since(prev)
	logger.Info("database pool metrics",
		"in_use", st.AcquiredConns(), "idle", st.IdleConns(), "max", st.MaxConns(),
		"acquires", d.acquires, "waits", d.waits, "wait_ms", d.waited.Milliseconds(),
		"canceled", d.canceled)

	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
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
