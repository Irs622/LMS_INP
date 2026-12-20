package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// Integration: Write persists a readable row (metadata round-trips through
// JSONB, nil actor stays NULL), and a Write inside a rolled-back transaction
// leaves no row — audit entries must commit or vanish with the change they
// describe. Only runs against a TEST_DATABASE_URL ending in _test.
func TestWriteIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	action := fmt.Sprintf("audit.test.%d", time.Now().UnixNano())
	entityID := int64(12345)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE action = $1`, action)
	})

	if err := Write(ctx, pool, Entry{
		Action:     action,
		EntityType: "audit_test",
		EntityID:   &entityID,
		Metadata:   map[string]any{"reason": "uji", "count": 2},
		IPAddress:  "127.0.0.1",
	}); err != nil {
		t.Fatalf("Write via pool: %v", err)
	}

	var (
		actorID  *int64
		metaJSON []byte
		ip       string
	)
	if err := pool.QueryRow(ctx, `
		SELECT actor_user_id, metadata, ip_address FROM audit_logs
		WHERE action = $1 AND entity_type = 'audit_test' AND entity_id = $2
	`, action, entityID).Scan(&actorID, &metaJSON, &ip); err != nil {
		t.Fatalf("read back audit row: %v", err)
	}
	if actorID != nil {
		t.Errorf("actor_user_id = %v, want NULL for system event", *actorID)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaJSON, &meta); err != nil {
		t.Fatalf("stored metadata is not JSON: %v", err)
	}
	if meta["reason"] != nil || meta["count"] != float64(2) { // reason stripped as PII key
		t.Errorf("stored metadata = %v", meta)
	}
	if ip != "127.0.0.1" {
		t.Errorf("ip_address = %q", ip)
	}

	// Rolled-back transaction: the audit row must not survive.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := Write(ctx, tx, Entry{Action: action, EntityType: "audit_test", EntityID: &entityID}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("Write via tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback tx: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM audit_logs WHERE action = $1`, action).Scan(&rows); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if rows != 1 {
		t.Errorf("audit rows after rollback = %d, want 1 (only the committed write)", rows)
	}
}
