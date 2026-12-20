-- +goose Up
-- Certificate verification tokens are stored only as SHA-256 hashes.
-- Existing tokens keep verifying: their hash is backfilled here, and the
-- plaintext column is dropped so a DB leak yields no usable links.
-- NOTE: this migration is one-way for token plaintext (see Down).
ALTER TABLE certificates ADD COLUMN verification_token_hash TEXT;
UPDATE certificates
SET verification_token_hash = encode(sha256(convert_to(verification_token, 'UTF8')), 'hex');
ALTER TABLE certificates ALTER COLUMN verification_token_hash SET NOT NULL;
ALTER TABLE certificates ADD CONSTRAINT uq_certificates_verification_token_hash UNIQUE (verification_token_hash);
ALTER TABLE certificates DROP COLUMN verification_token;

-- Session idle timeout tracking.
ALTER TABLE sessions ADD COLUMN last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
UPDATE sessions SET last_seen_at = created_at;

-- Audit hash chain (append-only evidence). Legacy rows get a marker hash;
-- new rows chain from the last entry_hash.
ALTER TABLE audit_logs ADD COLUMN prev_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_logs ADD COLUMN entry_hash TEXT NOT NULL DEFAULT '';
UPDATE audit_logs
SET entry_hash = encode(sha256(convert_to('legacy:' || id::text, 'UTF8')), 'hex')
WHERE entry_hash = '';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_logs_block_update() RETURNS trigger AS $$
BEGIN
    -- Allow only the FK-driven actor nullification on user deletion.
    IF OLD.actor_user_id IS NOT NULL AND NEW.actor_user_id IS NULL
       AND NEW.id = OLD.id AND NEW.action = OLD.action
       AND NEW.entity_type = OLD.entity_type
       AND NEW.entity_id IS NOT DISTINCT FROM OLD.entity_id
       AND NEW.metadata = OLD.metadata
       AND NEW.ip_address = OLD.ip_address
       AND NEW.prev_hash = OLD.prev_hash
       AND NEW.entry_hash = OLD.entry_hash
       AND NEW.created_at = OLD.created_at THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'audit_logs is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_audit_logs_append_only
BEFORE UPDATE ON audit_logs
FOR EACH ROW EXECUTE FUNCTION audit_logs_block_update();

-- +goose Down
-- Destructive-down guard: refuses while unrecoverable data exists unless
-- the operator acknowledged this exact migration in system_settings
-- (allow_destructive_migration_down='00008'); the ack row is consumed.
-- IRREVERSIBLE for certificate tokens: plaintext cannot be recovered from
-- hashes. Down restores a verification_token column filled with fresh
-- random tokens, so every previously issued verification link/QR stops
-- working; the audit hash chain and append-only trigger are also dropped.
-- Prefer rolling forward.
-- +goose StatementBegin
DO $$
BEGIN
    IF (EXISTS (SELECT 1 FROM certificates) OR EXISTS (SELECT 1 FROM audit_logs))
       AND NOT EXISTS (SELECT 1 FROM system_settings
                       WHERE key = 'allow_destructive_migration_down' AND value = '00008') THEN
        RAISE EXCEPTION 'refusing down 00008: certificate verification links would break (plaintext unrecoverable) and the audit hash chain would be dropped. Acknowledge via system_settings allow_destructive_migration_down=00008 (row is consumed), or roll forward / restore a backup instead.';
    END IF;
    DELETE FROM system_settings
    WHERE key = 'allow_destructive_migration_down' AND value = '00008';
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS trg_audit_logs_append_only ON audit_logs;
DROP FUNCTION IF EXISTS audit_logs_block_update();
ALTER TABLE audit_logs DROP COLUMN entry_hash;
ALTER TABLE audit_logs DROP COLUMN prev_hash;
ALTER TABLE sessions DROP COLUMN last_seen_at;
ALTER TABLE certificates ADD COLUMN verification_token TEXT;
UPDATE certificates SET verification_token = encode(sha256(convert_to(random()::text || clock_timestamp()::text || id::text, 'UTF8')), 'hex');
ALTER TABLE certificates ALTER COLUMN verification_token SET NOT NULL;
ALTER TABLE certificates ADD CONSTRAINT uq_certificates_verification_token UNIQUE (verification_token);
ALTER TABLE certificates DROP CONSTRAINT uq_certificates_verification_token_hash;
ALTER TABLE certificates DROP COLUMN verification_token_hash;
