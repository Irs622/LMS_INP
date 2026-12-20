package database

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/testdb"

	"github.com/jackc/pgx/v5"
)

// Integration: global lock order regression. WithTx takes the audit chain
// advisory lock before any row lock, so a transaction that locks a row
// then audits cannot deadlock against one that audits then locks the same
// row (the enrollment-vs-recompute deadlock). Both must finish promptly.
func TestWithTxChainLockOrderingIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	// Lock-order regression: row-then-audit vs audit-then-row.
	var rowUserID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status)
		VALUES ($1, 'test-hash', 'Baris Kunci Uji', 'internal', 'active') RETURNING id
	`, fmt.Sprintf("audit_lock_%d@example.test", time.Now().UnixNano())).Scan(&rowUserID); err != nil {
		t.Fatalf("insert lock row user: %v", err)
	}
	defer pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, rowUserID)

	started := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = WithTx(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, rowUserID); err != nil {
				return err
			}
			close(started)
			time.Sleep(200 * time.Millisecond) // hold the row lock
			return audit.Write(ctx, tx, audit.Entry{Action: "audit.lock.row-first", EntityType: "audit_test"})
		})
	}()
	go func() {
		defer wg.Done()
		<-started
		errs[1] = WithTx(ctx, pool, func(tx pgx.Tx) error {
			if err := audit.Write(ctx, tx, audit.Entry{Action: "audit.lock.audit-first", EntityType: "audit_test"}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, rowUserID)
			return err
		})
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("transactions deadlocked: chain lock ordering regressed")
	}
	for i, err := range errs {
		if err != nil {
			t.Errorf("tx %d: %v", i, err)
		}
	}
}
