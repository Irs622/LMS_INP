package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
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

// sensitiveMetadataKeys are stripped centrally so no caller can persist PII
// or free-text secrets into the audit trail (titles, filenames, reasons,
// emails, tokens). IDs, counts, statuses, and codes stay.
var sensitiveMetadataKeys = map[string]bool{
	"email": true, "email_sha256": true, "full_name": true, "phone": true,
	"organization_name": true, "filename": true, "reason": true,
	"review_notes": true, "title": true, "applicant_notes": true,
	"notes": true, "token": true, "password": true, "search": true,
	"recipient_name": true,
}

// SanitizeMetadata returns a PII-minimal copy of metadata.
func SanitizeMetadata(meta map[string]any) map[string]any {
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		if sensitiveMetadataKeys[strings.ToLower(k)] {
			continue
		}
		out[k] = v
	}
	return out
}

// Write inserts an audit_logs row using the supplied pool or transaction.
// Rows form a hash chain (entry_hash covers prev_hash + content) under an
// advisory lock, so deleting or editing history breaks the chain and is
// detectable; a trigger additionally blocks UPDATEs at the database level.
func Write(ctx context.Context, q DBTX, entry Entry) error {
	metaJSON, err := json.Marshal(SanitizeMetadata(entry.Metadata))
	if err != nil {
		return fmt.Errorf("marshal audit metadata: %w", err)
	}

	const query = `
		WITH lock AS (SELECT pg_advisory_xact_lock(727272) AS locked),
		prev AS (
			SELECT COALESCE((SELECT entry_hash FROM audit_logs ORDER BY id DESC LIMIT 1), '') AS h
			FROM lock
		)
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id, metadata, ip_address, prev_hash, entry_hash)
		SELECT $1::bigint, $2, $3, $4::bigint, $5::jsonb, $6, prev.h,
		       encode(sha256(convert_to(
		           prev.h || '|' || COALESCE($1::text, '') || '|' || $2 || '|' || $3 || '|' ||
		           COALESCE($4::text, '') || '|' || $5::jsonb::text || '|' || $6,
		           'UTF8')), 'hex')
		FROM prev
	`
	if _, err := q.Exec(ctx, query,
		entry.ActorUserID,
		entry.Action,
		entry.EntityType,
		entry.EntityID,
		metaJSON,
		entry.IPAddress,
	); err != nil {
		return fmt.Errorf("insert audit log: %w", err)
	}
	return nil
}
