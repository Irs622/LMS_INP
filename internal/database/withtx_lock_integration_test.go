package database

import (
	"context"
	"errors"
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

// Integration: WithNonAuditTx skips the global audit chain lock so non-audit
// writes proceed concurrently even while an audit transaction holds ChainLock,
// refuses accidental audit writes, and never deadlocks against WithTx on the
// same row.
func TestWithNonAuditTxConcurrentAndGuardIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	// Guard: calling audit.Write inside WithNonAuditTx fails loudly.
	err = WithNonAuditTx(ctx, pool, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, audit.Entry{Action: "audit.forbidden", EntityType: "audit_test"})
	})
	if !errors.Is(err, audit.ErrWriteForbiddenInNonAuditTx) {
		t.Fatalf("WithNonAuditTx audit.Write err = %v, want ErrWriteForbiddenInNonAuditTx", err)
	}

	var rowUserID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status)
		VALUES ($1, 'test-hash', 'NonAudit Lock Uji', 'internal', 'active') RETURNING id
	`, fmt.Sprintf("nonaudit_lock_%d@example.test", time.Now().UnixNano())).Scan(&rowUserID); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	defer pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, rowUserID)

	chainHeld := make(chan struct{})
	releaseChain := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- WithTx(ctx, pool, func(tx pgx.Tx) error {
			close(chainHeld)
			<-releaseChain
			return audit.Write(ctx, tx, audit.Entry{Action: "audit.non_audit_concurrency", EntityType: "audit_test"})
		})
	}()

	<-chainHeld
	// While WithTx holds the global ChainLock, WithNonAuditTx must commit
	// immediately without waiting for releaseChain.
	nonAuditDone := make(chan error, 1)
	go func() {
		nonAuditDone <- WithNonAuditTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE users SET phone = '0812345' WHERE id = $1`, rowUserID)
			return err
		})
	}()
	select {
	case err := <-nonAuditDone:
		if err != nil {
			close(releaseChain)
			t.Fatalf("WithNonAuditTx while ChainLock held failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		close(releaseChain)
		t.Fatal("WithNonAuditTx blocked on global audit ChainLock")
	}
	close(releaseChain)
	if err := <-txDone; err != nil {
		t.Fatalf("WithTx failed: %v", err)
	}
}
