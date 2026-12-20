-- +goose Up
-- CSRF tokens are now derived in-process from the raw session token and are
-- no longer stored. Keep the column (expand-contract) so a binary rollback
-- during the transition still works; drop it in a later release.
ALTER TABLE sessions DROP CONSTRAINT IF EXISTS chk_sessions_csrf_token_nonempty;
ALTER TABLE sessions ALTER COLUMN csrf_token SET DEFAULT '';
ALTER TABLE sessions ALTER COLUMN csrf_token DROP NOT NULL;

-- +goose Down
UPDATE sessions SET csrf_token = '' WHERE csrf_token IS NULL;
ALTER TABLE sessions ALTER COLUMN csrf_token SET NOT NULL;
ALTER TABLE sessions ALTER COLUMN csrf_token DROP DEFAULT;
