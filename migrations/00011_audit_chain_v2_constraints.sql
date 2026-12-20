-- +goose Up
-- Audit hash chain v2 + append-only TRUNCATE guard + tightened constraints.
--
-- Why v2: the v1 entry_hash covered actor_user_id, but that column is
-- nullified by FK when a user is deleted, so verification broke for every
-- row a deleted user had touched — indistinguishable from tampering.
-- Legacy rows (pre-00008) carried only a marker hash sha256('legacy:'||id)
-- with prev_hash='', not bound to their content at all.
--
-- This migration rebinds EVERY existing row into a v2 chain in id order:
-- the actor ID is snapshotted into metadata.actor_user_id (hashed, immune
-- to FK nullification), prev_hash links to the previous row, and
-- entry_hash = sha256(prev|action|entity_type|entity_id|metadata|ip).
-- This is a deliberate chain reset point: run `migrate verify-audit`
-- before upgrading if you need the pre-migration verdict recorded, because
-- after this migration only the v2 chain is verifiable. Rows written later
-- by an older binary (rolling deploy / rollback) default to hash_version=1
-- with the v1 formula; VerifyChain understands both, and the new binary
-- chains from whatever head exists. Backward compatible: no column is
-- dropped or renamed, old binaries keep working on the new schema.
--
-- The rebind must UPDATE audit_logs, which the append-only trigger blocks;
-- it is disabled only inside this migration transaction (owner-only DDL).

ALTER TABLE audit_logs ADD COLUMN hash_version SMALLINT NOT NULL DEFAULT 1;
ALTER TABLE audit_logs ADD CONSTRAINT chk_audit_logs_hash_version
    CHECK (hash_version IN (1, 2));
ALTER TABLE audit_logs ADD CONSTRAINT chk_audit_logs_metadata_object
    CHECK (jsonb_typeof(metadata) = 'object');

-- +goose StatementBegin
DO $$
DECLARE
    r RECORD;
    prev TEXT := '';
    new_meta JSONB;
BEGIN
    ALTER TABLE audit_logs DISABLE TRIGGER trg_audit_logs_append_only;
    FOR r IN SELECT id, actor_user_id, action, entity_type, entity_id, metadata, ip_address
             FROM audit_logs ORDER BY id ASC
    LOOP
        new_meta := r.metadata;
        IF r.actor_user_id IS NOT NULL AND NOT (new_meta ? 'actor_user_id') THEN
            new_meta := new_meta || jsonb_build_object('actor_user_id', r.actor_user_id);
        END IF;
        UPDATE audit_logs
        SET metadata = new_meta,
            prev_hash = prev,
            entry_hash = encode(sha256(convert_to(
                prev || '|' || r.action || '|' || r.entity_type || '|' ||
                COALESCE(r.entity_id::text, '') || '|' || new_meta::text || '|' || r.ip_address,
                'UTF8')), 'hex'),
            hash_version = 2
        WHERE id = r.id
        RETURNING entry_hash INTO prev;
    END LOOP;
    ALTER TABLE audit_logs ENABLE TRIGGER trg_audit_logs_append_only;
END $$;
-- +goose StatementEnd

-- After the rebind every hash is a full SHA-256 hex digest; enforce it so
-- a future writer cannot silently store a marker/empty hash again.
ALTER TABLE audit_logs ADD CONSTRAINT chk_audit_logs_entry_hash_format
    CHECK (entry_hash ~ '^[0-9a-f]{64}$');
ALTER TABLE audit_logs ADD CONSTRAINT chk_audit_logs_prev_hash_format
    CHECK (prev_hash = '' OR prev_hash ~ '^[0-9a-f]{64}$');

-- TRUNCATE bypasses row-level DELETE triggers; block it explicitly. The
-- table owner can still disable triggers / DROP the table — that residual
-- is an operations concern (least-privilege DB roles), not fixable here.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_logs_block_truncate() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'audit_logs is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_audit_logs_no_truncate
BEFORE TRUNCATE ON audit_logs
FOR EACH STATEMENT EXECUTE FUNCTION audit_logs_block_truncate();

-- Tightened value constraints (preflight in internal/database checks the
-- live data first and fails `migrate up` with an actionable message).
ALTER TABLE assessment_attempts ADD CONSTRAINT chk_assessment_attempts_score_range
    CHECK ((score IS NULL OR score >= 0)
       AND (max_score IS NULL OR max_score >= 0)
       AND (score IS NULL OR max_score IS NULL OR score <= max_score));
ALTER TABLE sessions ADD CONSTRAINT chk_sessions_expiry_after_creation
    CHECK (expires_at > created_at);

-- +goose Down
-- Reversible for schema shape: drops the v2 column, TRUNCATE guard, and the
-- tightened constraints. Audit hashes stay in v2 format (content-bound,
-- actor snapshotted in metadata); an older binary chains new v1 rows from
-- the existing head, and re-running Up rebinds everything to v2 again.
ALTER TABLE sessions DROP CONSTRAINT chk_sessions_expiry_after_creation;
ALTER TABLE assessment_attempts DROP CONSTRAINT chk_assessment_attempts_score_range;
DROP TRIGGER IF EXISTS trg_audit_logs_no_truncate ON audit_logs;
DROP FUNCTION IF EXISTS audit_logs_block_truncate();
ALTER TABLE audit_logs DROP CONSTRAINT chk_audit_logs_prev_hash_format;
ALTER TABLE audit_logs DROP CONSTRAINT chk_audit_logs_entry_hash_format;
ALTER TABLE audit_logs DROP CONSTRAINT chk_audit_logs_metadata_object;
ALTER TABLE audit_logs DROP CONSTRAINT chk_audit_logs_hash_version;
ALTER TABLE audit_logs DROP COLUMN hash_version;
