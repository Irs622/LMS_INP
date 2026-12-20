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
DROP INDEX IF EXISTS idx_certificates_pdf_retry_due;

ALTER TABLE certificates
    DROP COLUMN pdf_claimed_at,
    DROP COLUMN pdf_claim_token,
    DROP COLUMN pdf_next_retry_at,
    DROP COLUMN pdf_attempt_count;
