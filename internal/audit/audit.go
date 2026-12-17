package audit

import (
	"context"
	"encoding/json"
	"fmt"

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

// Write inserts an audit_logs row using the supplied pool or transaction.
func Write(ctx context.Context, q DBTX, entry Entry) error {
	meta := entry.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal audit metadata: %w", err)
	}

	const query = `
		INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id, metadata, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6)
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
