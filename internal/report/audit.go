package report

import (
	"context"
	"encoding/json"
	"fmt"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/validate"
	"strings"
)

// ListAuditLogs queries audit_logs with optional action, entity_type, and search filtering.
// ListAuditLogs returns audit rows. Non-super-admin viewers (learning_admin,
// who has read access per ADR-009) get PII-redacted rows: sensitive metadata
// keys removed, IP masked, super-admin actor email hidden, and search limited
// to action/entity so it cannot be used as an email/IP oracle.
func (s *Service) ListAuditLogs(ctx context.Context, viewerIsSuperAdmin bool, actionFilter, entityFilter, search string, page, pageSize int) ([]AuditLogRow, int, error) {
	if page < 1 {
		page = 1
	} else if page > 1000 {
		page = 1000
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 30
	}
	act := strings.TrimSpace(actionFilter)
	ent := strings.TrimSpace(entityFilter)
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM audit_logs al
		LEFT JOIN users u ON u.id = al.actor_user_id
		WHERE ($1 = '' OR al.action = $1)
		  AND ($2 = '' OR al.entity_type = $2)
		  AND ($3 = '' OR LOWER(al.action) LIKE $3 OR LOWER(al.entity_type) LIKE $3 OR ($4 AND (LOWER(COALESCE(u.email, '')) LIKE $3 OR LOWER(al.ip_address) LIKE $3)))
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, act, ent, searchLike, viewerIsSuperAdmin).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit logs: %w", err)
	}

	const listQ = `
		SELECT al.id, COALESCE(u.full_name, 'Sistem'), COALESCE(u.email, ''),
		       al.action, al.entity_type, al.entity_id, al.metadata::text, al.ip_address, al.created_at,
		       EXISTS (SELECT 1 FROM user_roles ur JOIN roles ro ON ro.id = ur.role_id WHERE ur.user_id = al.actor_user_id AND ro.code = 'super_admin')
		FROM audit_logs al
		LEFT JOIN users u ON u.id = al.actor_user_id
		WHERE ($1 = '' OR al.action = $1)
		  AND ($2 = '' OR al.entity_type = $2)
		  AND ($3 = '' OR LOWER(al.action) LIKE $3 OR LOWER(al.entity_type) LIKE $3 OR ($6 AND (LOWER(COALESCE(u.email, '')) LIKE $3 OR LOWER(al.ip_address) LIKE $3)))
		ORDER BY al.created_at DESC, al.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, act, ent, searchLike, pageSize, (page-1)*pageSize, viewerIsSuperAdmin)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()

	var list []AuditLogRow
	for rows.Next() {
		var r AuditLogRow
		var actorIsSuperAdmin bool
		if err := rows.Scan(&r.ID, &r.ActorName, &r.ActorEmail, &r.Action, &r.EntityType, &r.EntityID, &r.Metadata, &r.IPAddress, &r.CreatedAt, &actorIsSuperAdmin); err != nil {
			return nil, 0, fmt.Errorf("scan audit log row: %w", err)
		}
		// Metadata redaction uses the exact write-side sanitizer for
		// EVERY viewer, super admins included: historical rows may carry
		// PII keys that writers no longer record, and the audit page must
		// not become the place that PII survives.
		r.Metadata = redactAuditMetadata(r.Metadata)
		if !viewerIsSuperAdmin {
			r.IPAddress = maskIPAddress(r.IPAddress)
			if actorIsSuperAdmin {
				r.ActorEmail = ""
			}
		}
		list = append(list, r)
	}
	return list, total, rows.Err()
}

// redactAuditMetadata strips PII keys from audit metadata JSON using the
// same sanitizer as the write path (audit.SanitizeMetadata, recursive and
// case-insensitive), including historical rows written before writers
// stopped recording redundant PII. Read-side redaction must never be
// narrower than write-side sanitization.
func redactAuditMetadata(metadata string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(metadata), &m); err != nil {
		return "{}"
	}
	b, err := json.Marshal(audit.SanitizeMetadata(m))
	if err != nil {
		return "{}"
	}
	return string(b)
}

func maskIPAddress(ip string) string {
	if i := strings.LastIndex(ip, "."); i >= 0 {
		return ip[:i+1] + "x"
	}
	if i := strings.LastIndex(ip, ":"); i >= 0 {
		return ip[:i+1] + "x"
	}
	return ip
}

// AuditEvent records a sensitive-read audit event (API admin reads, exports,
// audit-log viewing). Metadata must stay PII-minimal: IDs/counts/filters only.
func (s *Service) AuditEvent(ctx context.Context, actorID int64, action, entityType string, metadata map[string]any, ip string) error {
	return audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &actorID,
		Action:      action,
		EntityType:  entityType,
		Metadata:    metadata,
		IPAddress:   ip,
	})
}
