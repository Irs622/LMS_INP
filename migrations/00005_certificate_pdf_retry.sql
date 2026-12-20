-- +goose Up
-- Automatic PDF render retry state for certificates. pdf_attempt_count is the
-- consecutive-failure budget (reset on success or manual retry),
-- pdf_next_retry_at schedules the next automatic attempt (NULL when due
-- immediately or when the budget is exhausted), and pdf_claim_token /
-- pdf_claimed_at form a short lease so only one renderer (worker, download,
-- or manual retry) generates a certificate PDF at a time; the token fences
-- finalize/failure updates against a renderer whose lease expired.
ALTER TABLE certificates
    ADD COLUMN pdf_attempt_count INT NOT NULL DEFAULT 0 CHECK (pdf_attempt_count >= 0),
    ADD COLUMN pdf_next_retry_at TIMESTAMPTZ,
    ADD COLUMN pdf_claim_token TEXT NOT NULL DEFAULT '',
    ADD COLUMN pdf_claimed_at TIMESTAMPTZ;

CREATE INDEX idx_certificates_pdf_retry_due
    ON certificates (pdf_next_retry_at, issued_at)
    WHERE status = 'active' AND pdf_status IN ('pending', 'failed');

-- +goose Down
-- Destructive-down guard: refuses while unrecoverable data exists unless
-- the operator acknowledged this exact migration in system_settings
-- (allow_destructive_migration_down='00005'); the ack row is consumed.
-- +goose StatementBegin
DO $$
BEGIN
    IF (EXISTS (SELECT 1 FROM certificates WHERE pdf_attempt_count > 0 OR pdf_next_retry_at IS NOT NULL OR pdf_claim_token <> ''))
       AND NOT EXISTS (SELECT 1 FROM system_settings
                       WHERE key = 'allow_destructive_migration_down' AND value = '00005') THEN
        RAISE EXCEPTION 'refusing down 00005: certificate PDF retry/lease state would be destroyed. Acknowledge via system_settings allow_destructive_migration_down=00005 (row is consumed), or roll forward / restore a backup instead.';
    END IF;
    DELETE FROM system_settings
    WHERE key = 'allow_destructive_migration_down' AND value = '00005';
END $$;
-- +goose StatementEnd

DROP INDEX IF EXISTS idx_certificates_pdf_retry_due;

ALTER TABLE certificates
    DROP COLUMN pdf_claimed_at,
    DROP COLUMN pdf_claim_token,
    DROP COLUMN pdf_next_retry_at,
    DROP COLUMN pdf_attempt_count;
