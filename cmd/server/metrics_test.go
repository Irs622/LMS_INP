package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"
)

func TestPoolCountersSince(t *testing.T) {
	prev := poolCounters{acquires: 10, waits: 2, canceled: 1, waited: time.Second}
	cur := poolCounters{acquires: 25, waits: 5, canceled: 1, waited: 3 * time.Second}
	want := poolCounters{acquires: 15, waits: 3, waited: 2 * time.Second}
	if got := cur.since(prev); got != want {
		t.Errorf("since = %+v, want %+v", got, want)
	}
}

// One connection held and one request made to wait must show up in the log.
func TestLogMetrics_ReportsWaitingRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.ConnectWithPoolConfig(ctx, testdb.URL(t), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	prev := readPoolCounters(pool.Stat())

	held, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, held.Release)
	if _, err := pool.Exec(ctx, `SELECT 1`); err != nil { // waits for held
		t.Fatal(err)
	}

	var buf bytes.Buffer
	certSvc := certificate.NewService(pool, nil, "http://127.0.0.1", time.UTC)
	httpMetrics := web.NewHTTPMetrics()
	httpMetrics.Observe(200, 12*time.Millisecond)
	httpMetrics.Observe(429, 25*time.Millisecond)
	logMetrics(ctx, pool, certSvc, httpMetrics, slog.New(slog.NewJSONHandler(&buf, nil)), prev)

	lines := map[string]map[string]any{}
	for dec := json.NewDecoder(&buf); dec.More(); {
		var l map[string]any
		if err := dec.Decode(&l); err != nil {
			t.Fatal(err)
		}
		lines[l["msg"].(string)] = l
	}
	p := lines["database pool metrics"]
	if p["max"] != 1.0 || p["acquires"] != 2.0 || p["waits"].(float64) < 1 || p["wait_ms"].(float64) < 1 {
		t.Errorf("pool line = %v", p)
	}
	hm := lines["http request metrics"]
	if hm["requests"] != 2.0 || hm["status_4xx"] != 1.0 || hm["status_429"] != 1.0 || hm["p95_ms"] != 25.0 {
		t.Errorf("http metrics line = %v", hm)
	}
	dl := lines["database lock metrics"]
	for _, k := range []string{"active_queries", "waiting_locks", "waiting_advisory", "longest_tx_seconds"} {
		if _, ok := dl[k].(float64); !ok {
			t.Errorf("lock line has no %s: %v", k, dl)
		}
	}
	q := lines["certificate pdf queue metrics"]
	for _, k := range []string{"due", "waiting", "exhausted", "oldest_due_seconds"} {
		if _, ok := q[k].(float64); !ok {
			t.Errorf("queue line has no %s: %v", k, q)
		}
	}
}
