package audit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type fakeDBTX struct {
	calls int
	sql   string
	args  []any
	err   error
}

func (f *fakeDBTX) Exec(_ context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	f.calls++
	f.sql = sql
	f.args = arguments
	if f.err != nil {
		return pgconn.CommandTag{}, f.err
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestWriteInsertsEntryWithJSONMetadata(t *testing.T) {
	actorID := int64(7)
	entityID := int64(42)
	q := &fakeDBTX{}

	err := Write(context.Background(), q, Entry{
		ActorUserID: &actorID,
		Action:      "module.created",
		EntityType:  "course_module",
		EntityID:    &entityID,
		Metadata:    map[string]any{"course_id": int64(3), "title": "Modul 1", "email": "a@b.test"},
		IPAddress:   "127.0.0.1",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if q.calls != 1 {
		t.Fatalf("Exec calls = %d, want 1", q.calls)
	}
	if !strings.Contains(q.sql, "INSERT INTO audit_logs") {
		t.Errorf("sql = %q, want INSERT INTO audit_logs", q.sql)
	}
	if len(q.args) != 7 {
		t.Fatalf("args = %d, want 7", len(q.args))
	}
	if got := q.args[0].(*int64); got == nil || *got != actorID {
		t.Errorf("actor arg = %v, want %d", q.args[0], actorID)
	}
	if q.args[1] != "module.created" || q.args[2] != "course_module" {
		t.Errorf("action/entity args = %v/%v", q.args[1], q.args[2])
	}
	if got := q.args[3].(*int64); got == nil || *got != entityID {
		t.Errorf("entity id arg = %v, want %d", q.args[3], entityID)
	}
	var meta map[string]any
	if err := json.Unmarshal(q.args[4].([]byte), &meta); err != nil {
		t.Fatalf("metadata arg is not JSON: %v", err)
	}
	// PII keys (title/email) are stripped centrally; IDs stay.
	// PII stripped; actor ID snapshotted into hashed metadata (v2 chain
	// survives FK nullification of the actor column).
	if meta["course_id"] != float64(3) || meta["title"] != nil || meta["email"] != nil || meta["actor_user_id"] != float64(actorID) {
		t.Errorf("metadata = %v, want course_id + actor_user_id only", meta)
	}
	if !strings.Contains(q.sql, "entry_hash") || !strings.Contains(q.sql, "pg_advisory_xact_lock") {
		t.Errorf("sql lacks hash-chain insert: %q", q.sql)
	}
	if q.args[5] != "127.0.0.1" {
		t.Errorf("ip arg = %v", q.args[5])
	}
}

// A nil metadata map must become an empty JSON object, not SQL NULL or the
// JSON literal null: audit_logs.metadata is NOT NULL and readers expect an
// object. Nil actor/entity (system events) pass through as NULL.
func TestWriteNilMetadataBecomesEmptyObject(t *testing.T) {
	q := &fakeDBTX{}
	err := Write(context.Background(), q, Entry{
		Action:     "registration.submitted",
		EntityType: "registration_request",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := string(q.args[4].([]byte)); got != "{}" {
		t.Errorf("metadata arg = %s, want {}", got)
	}
	if q.args[0].(*int64) != nil || q.args[3].(*int64) != nil {
		t.Errorf("nil actor/entity should stay nil, got %v/%v", q.args[0], q.args[3])
	}
}

func TestWriteUnmarshalableMetadataFailsBeforeExec(t *testing.T) {
	q := &fakeDBTX{}
	err := Write(context.Background(), q, Entry{
		Action:     "x.y",
		EntityType: "thing",
		Metadata:   map[string]any{"channel": make(chan int)},
	})
	if err == nil || !strings.Contains(err.Error(), "marshal audit metadata") {
		t.Fatalf("err = %v, want marshal audit metadata error", err)
	}
	if q.calls != 0 {
		t.Errorf("Exec calls = %d, want 0 when metadata cannot be marshaled", q.calls)
	}
}

func TestWriteExecErrorIsWrapped(t *testing.T) {
	sentinel := errors.New("connection reset")
	q := &fakeDBTX{err: sentinel}
	err := Write(context.Background(), q, Entry{Action: "x.y", EntityType: "thing"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want wrapped sentinel", err)
	}
	if !strings.Contains(err.Error(), "insert audit log") {
		t.Errorf("err = %v, want insert audit log context", err)
	}
}

func TestSanitizeMetadataRecursesAndIgnoresCase(t *testing.T) {
	out := SanitizeMetadata(map[string]any{
		"Email":  "a@b.test",
		"nested": map[string]any{"full_name": "Nama", "count": 2},
		"list":   []any{map[string]any{"token": "secret", "id": 1}},
		"status": "active",
	})
	if out["Email"] != nil || out["status"] != "active" {
		t.Fatalf("sanitized = %v", out)
	}
	nested := out["nested"].(map[string]any)
	if nested["full_name"] != nil || nested["count"] != 2 {
		t.Errorf("nested = %v, want count only", nested)
	}
	item := out["list"].([]any)[0].(map[string]any)
	if item["token"] != nil || item["id"] != 1 {
		t.Errorf("list item = %v, want id only", item)
	}
}

type markedNonAuditDBTX struct {
	fakeDBTX
}

func (markedNonAuditDBTX) NonAuditTx() bool { return true }

func TestWriteAndAcquireChainLockRefuseNonAuditTx(t *testing.T) {
	q := &fakeDBTX{}
	ctx := WithNoAuditTx(context.Background())

	if err := AcquireChainLock(ctx, q); !errors.Is(err, ErrWriteForbiddenInNonAuditTx) {
		t.Fatalf("AcquireChainLock(WithNoAuditTx) = %v, want ErrWriteForbiddenInNonAuditTx", err)
	}
	if err := Write(ctx, q, Entry{Action: "x.y", EntityType: "thing"}); !errors.Is(err, ErrWriteForbiddenInNonAuditTx) {
		t.Fatalf("Write(WithNoAuditTx) = %v, want ErrWriteForbiddenInNonAuditTx", err)
	}
	if q.calls != 0 {
		t.Fatalf("expected 0 SQL calls when forbidden, got %d", q.calls)
	}

	// Even with a normal context, a NonAuditTxMarker wrapper must refuse.
	mq := &markedNonAuditDBTX{}
	if err := AcquireChainLock(context.Background(), mq); !errors.Is(err, ErrWriteForbiddenInNonAuditTx) {
		t.Fatalf("AcquireChainLock(NonAuditTxMarker) = %v, want ErrWriteForbiddenInNonAuditTx", err)
	}
	if err := Write(context.Background(), mq, Entry{Action: "x.y", EntityType: "thing"}); !errors.Is(err, ErrWriteForbiddenInNonAuditTx) {
		t.Fatalf("Write(NonAuditTxMarker) = %v, want ErrWriteForbiddenInNonAuditTx", err)
	}
	if mq.calls != 0 {
		t.Fatalf("expected 0 SQL calls on marked tx, got %d", mq.calls)
	}
}
