package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBTX abstracts *pgxpool.Pool and pgx.Tx so audit logs can be written inside or outside transactions.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Entry represents a single append-only audit log event.
type Entry struct {
	ActorUserID *int64
	Action      string
	EntityType  string
	EntityID    *int64
	Metadata    map[string]any
	IPAddress   string
}

// ChainLockKey namespaces the advisory lock that serializes audit hash
// chain appends. LOCK ORDERING RULE: this lock must be acquired before any
// row lock in a transaction that will write audit entries; otherwise a
// transaction holding a row lock (e.g. an enrollment) and waiting for the
// chain lock deadlocks against a transaction holding the chain lock and
// waiting for that row. database.WithTx acquires it first for every
// transaction, which makes the order global: chain lock, then rows.
// audit.Write re-acquires it (re-entrant within the same transaction) so
// pool-level writes and manually opened transactions stay chained too —
// but a manual transaction must call AcquireChainLock before taking row
// locks if it will write audit entries.
const ChainLockKey int64 = 727272

// ErrWriteForbiddenInNonAuditTx is returned if audit.Write or AcquireChainLock
// is invoked inside a database.WithNonAuditTx transaction. Non-audit
// transactions skip the global chain lock at transaction start; acquiring it
// after taking row locks would violate the global lock order (chain lock ->
// row locks) and risk a deadlock.
var ErrWriteForbiddenInNonAuditTx = errors.New("audit log write forbidden inside non-audit transaction: use database.WithTx")

type noAuditTxKey struct{}

// NonAuditTxMarker can be implemented by a DBTX wrapper (such as
// database.WithNonAuditTx) to enforce at runtime that no audit log write or
// chain lock acquisition happens inside a lock-free write transaction.
type NonAuditTxMarker interface {
	NonAuditTx() bool
}

// WithNoAuditTx marks ctx as belonging to a non-audit write transaction.
func WithNoAuditTx(ctx context.Context) context.Context {
	return context.WithValue(ctx, noAuditTxKey{}, true)
}

func isForbiddenNonAuditTx(ctx context.Context, q DBTX) bool {
	if v, _ := ctx.Value(noAuditTxKey{}).(bool); v {
		return true
	}
	if m, ok := q.(NonAuditTxMarker); ok && m.NonAuditTx() {
		return true
	}
	return false
}

// AcquireChainLock takes the transaction-scoped audit chain lock. It is a
// no-op wait when the current transaction already holds it.
func AcquireChainLock(ctx context.Context, q DBTX) error {
	if isForbiddenNonAuditTx(ctx, q) {
		return ErrWriteForbiddenInNonAuditTx
	}
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, ChainLockKey); err != nil {
		return fmt.Errorf("acquire audit chain lock: %w", err)
	}
	return nil
}

// sensitiveMetadataKeys are stripped centrally so no caller can persist PII
// or free-text secrets into the audit trail (titles, filenames, reasons,
// emails, tokens). IDs, counts, statuses, and codes stay. The same set is
// applied on read (report.ListAuditLogs) so historical rows written before
// write-side sanitization are redacted identically.
var sensitiveMetadataKeys = map[string]bool{
	"email": true, "email_sha256": true, "full_name": true, "phone": true,
	"organization_name": true, "filename": true, "reason": true,
	"review_notes": true, "title": true, "applicant_notes": true,
	"notes": true, "token": true, "password": true, "search": true,
	"recipient_name": true,
}

// SanitizeMetadata returns a PII-minimal copy of metadata, recursing into
// nested maps and slices so a sensitive key cannot hide one level down.
// Free-text *_filter values are restricted to safe short identifiers so
// arbitrary admin input cannot persist in the append-only audit trail.
func SanitizeMetadata(meta map[string]any) map[string]any {
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		lower := strings.ToLower(k)
		if sensitiveMetadataKeys[lower] {
			continue
		}
		if strings.HasSuffix(lower, "_filter") {
			if s, ok := v.(string); ok {
				if !isSafeFilterToken(s) {
					out[k] = "[redacted]"
					continue
				}
			}
		}
		out[k] = sanitizeValue(v)
	}
	return out
}

func isSafeFilterToken(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func sanitizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return SanitizeMetadata(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = sanitizeValue(item)
		}
		return out
	default:
		return v
	}
}

// Write inserts an audit_logs row using the supplied pool or transaction.
// Rows form a hash chain (entry_hash covers prev_hash + content) under the
// chain advisory lock, so deleting or editing history breaks the chain and
// is detectable via VerifyChain; triggers additionally block UPDATE, DELETE,
// and TRUNCATE at the database level.
//
// Hash version 2 (migration 00011) deliberately excludes the
// actor_user_id COLUMN from the hash: that column is nullified by FK when
// a user is deleted, which used to break verification for every row the
// deleted user ever touched. The actor ID is instead snapshotted into the
// (hashed) metadata as actor_user_id, so attribution stays tamper-evident
// after nullification. Version 1 rows (written by older binaries on the
// new schema, hash_version defaults to 1) keep the old formula and are
// verified as such.
type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func Write(ctx context.Context, q DBTX, entry Entry) error {
	if isForbiddenNonAuditTx(ctx, q) {
		return ErrWriteForbiddenInNonAuditTx
	}
	meta := SanitizeMetadata(entry.Metadata)
	if entry.ActorUserID != nil {
		meta["actor_user_id"] = *entry.ActorUserID
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal audit metadata: %w", err)
	}

	// Pool-level writes must run inside an explicit transaction where
	// AcquireChainLock executes BEFORE the INSERT statement begins. In
	// PostgreSQL READ COMMITTED, a single-statement CTE `WITH lock AS
	// (SELECT pg_advisory_xact_lock(...)), prev AS (SELECT ...)` takes its
	// snapshot at statement start (before the lock is acquired), causing
	// concurrent pool-level writes to read the same prev_hash and fork the chain.
	if beginner, ok := q.(txBeginner); ok {
		tx, err := beginner.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin audit tx: %w", err)
		}
		if err := AcquireChainLock(ctx, tx); err != nil {
			_ = tx.Rollback(context.Background())
			return err
		}
		if err := insertAuditRow(ctx, tx, entry, metaJSON); err != nil {
			_ = tx.Rollback(context.Background())
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit audit tx: %w", err)
		}
		return nil
	}

	// For a caller-supplied pgx.Tx (such as a manual tx that did not use
	// database.WithTx), ensure AcquireChainLock runs as an earlier statement
	// before INSERT starts its snapshot; inside database.WithTx this is a
	// re-entrant no-op because the lock is already held.
	if _, isTx := q.(pgx.Tx); isTx {
		if err := AcquireChainLock(ctx, q); err != nil {
			return err
		}
	}

	return insertAuditRow(ctx, q, entry, metaJSON)
}

func insertAuditRow(ctx context.Context, q DBTX, entry Entry, metaJSON []byte) error {
	const query = `
		WITH lock AS (SELECT pg_advisory_xact_lock($7) AS locked),
		prev AS (
			SELECT COALESCE((SELECT entry_hash FROM audit_logs ORDER BY id DESC LIMIT 1), '') AS h
			FROM lock
		)
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id, metadata, ip_address, prev_hash, entry_hash, hash_version)
		SELECT $1::bigint, $2, $3, $4::bigint, $5::jsonb, $6, prev.h,
		       encode(sha256(convert_to(
		           prev.h || '|' || $2 || '|' || $3 || '|' ||
		           COALESCE($4::text, '') || '|' || $5::jsonb::text || '|' || $6,
		           'UTF8')), 'hex'),
		       2
		FROM prev
	`
	if _, err := q.Exec(ctx, query,
		entry.ActorUserID,
		entry.Action,
		entry.EntityType,
		entry.EntityID,
		metaJSON,
		entry.IPAddress,
		ChainLockKey,
	); err != nil {
		return fmt.Errorf("insert audit log: %w", err)
	}
	return nil
}

// Checkpoint captures the latest head of the audit_logs hash chain for
// external off-host anchoring so tail truncation by a DB owner is detectable.
type Checkpoint struct {
	ID          int64     `json:"id"`
	EntryHash   string    `json:"entry_hash"`
	HashVersion int       `json:"hash_version"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	ExportedAt  time.Time `json:"exported_at"`
}

// LatestCheckpoint returns the newest audit_logs row's chain head. When the
// table is empty it returns a zero-ID checkpoint with ExportedAt set.
func LatestCheckpoint(ctx context.Context, pool *pgxpool.Pool) (Checkpoint, error) {
	cp := Checkpoint{ExportedAt: time.Now().UTC()}
	err := pool.QueryRow(ctx, `
		SELECT id, entry_hash, hash_version, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT 1
	`).Scan(&cp.ID, &cp.EntryHash, &cp.HashVersion, &cp.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return cp, nil
	}
	if err != nil {
		return Checkpoint{}, fmt.Errorf("read latest audit checkpoint: %w", err)
	}
	cp.CreatedAt = cp.CreatedAt.UTC()
	return cp, nil
}

// ChainReport summarizes a VerifyChain pass.
type ChainReport struct {
	Total  int
	Legacy int // pre-00008 marker rows not bound to content (only before migration 00011)
	V1     int
	V2     int
	// BrokenID is the first row whose prev_hash does not link to the
	// previous row or whose entry_hash does not recompute; 0 when intact.
	BrokenID int64
	Reason   string
}

// VerifyChain recomputes every audit row's hash in ID order and checks the
// prev_hash linkage. Hash recomputation happens in SQL so the jsonb text
// canonicalization matches the writer exactly. Legacy marker rows
// (entry_hash = sha256('legacy:'||id), prev_hash=”) are counted but not
// content-verified — migration 00011 rebinds them into the v2 chain, after
// which Legacy should be 0. A v1 row whose actor was nullified by user
// deletion will report broken: that ambiguity is exactly what v2 removes.
func VerifyChain(ctx context.Context, pool *pgxpool.Pool) (ChainReport, error) {
	const q = `
		SELECT id, prev_hash, entry_hash, hash_version,
		       CASE
		         WHEN hash_version >= 2 THEN encode(sha256(convert_to(
		             prev_hash || '|' || action || '|' || entity_type || '|' ||
		             COALESCE(entity_id::text, '') || '|' || metadata::text || '|' || ip_address,
		             'UTF8')), 'hex')
		         WHEN prev_hash = '' AND entry_hash = encode(sha256(convert_to('legacy:' || id::text, 'UTF8')), 'hex')
		             THEN entry_hash
		         ELSE encode(sha256(convert_to(
		             prev_hash || '|' || COALESCE(actor_user_id::text, '') || '|' || action || '|' || entity_type || '|' ||
		             COALESCE(entity_id::text, '') || '|' || metadata::text || '|' || ip_address,
		             'UTF8')), 'hex')
		       END AS recomputed,
		       (prev_hash = '' AND hash_version < 2 AND
		        entry_hash = encode(sha256(convert_to('legacy:' || id::text, 'UTF8')), 'hex')) AS is_legacy
		FROM audit_logs
		ORDER BY id ASC
	`
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return ChainReport{}, fmt.Errorf("query audit chain: %w", err)
	}
	defer rows.Close()

	var rep ChainReport
	prevEntry := ""
	first := true
	for rows.Next() {
		var (
			id         int64
			prevHash   string
			entryHash  string
			version    int
			recomputed string
			isLegacy   bool
		)
		if err := rows.Scan(&id, &prevHash, &entryHash, &version, &recomputed, &isLegacy); err != nil {
			return rep, fmt.Errorf("scan audit chain row: %w", err)
		}
		rep.Total++
		switch {
		case isLegacy:
			rep.Legacy++
		case version >= 2:
			rep.V2++
		default:
			rep.V1++
		}
		if rep.BrokenID == 0 {
			switch {
			case isLegacy && !first && prevHash != "" && prevHash != prevEntry:
				rep.BrokenID, rep.Reason = id, "legacy row prev_hash does not link to previous entry"
			case !isLegacy && !first && prevHash != prevEntry:
				rep.BrokenID, rep.Reason = id, "prev_hash does not link to previous entry (row deleted or reordered)"
			case !isLegacy && first && prevHash != "":
				rep.BrokenID, rep.Reason = id, "first row prev_hash is not empty (earlier rows deleted)"
			case recomputed != entryHash:
				rep.BrokenID, rep.Reason = id, "entry_hash does not recompute from row content (row edited, or v1 actor nullified)"
			}
		}
		prevEntry = entryHash
		first = false
	}
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("read audit chain: %w", err)
	}
	return rep, nil
}
