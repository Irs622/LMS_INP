-- +goose Up
-- Stage reapplication data on the pending request instead of overwriting the
-- existing inactive account before administrator approval. The pending values
-- are applied to users only on approval; pending_password_hash is cleared when
-- the request is approved or rejected.
ALTER TABLE registration_requests
    ADD COLUMN is_reapplication BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN pending_full_name TEXT NOT NULL DEFAULT '',
    ADD COLUMN pending_organization_name TEXT NOT NULL DEFAULT '',
    ADD COLUMN pending_phone TEXT NOT NULL DEFAULT '',
    ADD COLUMN pending_password_hash TEXT NOT NULL DEFAULT '';

ALTER TABLE registration_requests
    ADD CONSTRAINT chk_registration_requests_pending_reapplication CHECK (
        (NOT is_reapplication AND pending_password_hash = '')
        OR (is_reapplication AND BTRIM(pending_full_name) <> '')
    );

-- +goose Down
-- Destructive-down guard: refuses while unrecoverable data exists unless
-- the operator acknowledged this exact migration in system_settings
-- (allow_destructive_migration_down='00003'); the ack row is consumed.
-- +goose StatementBegin
DO $$
BEGIN
    IF (EXISTS (SELECT 1 FROM registration_requests WHERE is_reapplication))
       AND NOT EXISTS (SELECT 1 FROM system_settings
                       WHERE key = 'allow_destructive_migration_down' AND value = '00003') THEN
        RAISE EXCEPTION 'refusing down 00003: pending reapplication data (incl. staged password hashes) would be destroyed. Acknowledge via system_settings allow_destructive_migration_down=00003 (row is consumed), or roll forward / restore a backup instead.';
    END IF;
    DELETE FROM system_settings
    WHERE key = 'allow_destructive_migration_down' AND value = '00003';
END $$;
-- +goose StatementEnd

ALTER TABLE registration_requests
    DROP CONSTRAINT chk_registration_requests_pending_reapplication;

ALTER TABLE registration_requests
    DROP COLUMN pending_password_hash,
    DROP COLUMN pending_phone,
    DROP COLUMN pending_organization_name,
    DROP COLUMN pending_full_name,
    DROP COLUMN is_reapplication;
