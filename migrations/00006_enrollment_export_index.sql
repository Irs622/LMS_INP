-- +goose Up
-- Supports keyset pagination of the enrollment CSV export, ordered by
-- (enrolled_at DESC, id DESC). The table is small at target scale, so a
-- plain index build (brief lock) is acceptable.
CREATE INDEX idx_enrollments_enrolled_id ON enrollments (enrolled_at DESC, id DESC);

-- +goose Down
-- Index-only migration: fully reversible, no data loss.
DROP INDEX IF EXISTS idx_enrollments_enrolled_id;
