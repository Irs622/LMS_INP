-- +goose Up
-- CSRF tokens are now derived in-process from the raw session token and are
-- no longer stored. Keep the column (expand-contract) so a binary rollback
-- during the transition still works; drop it in a later release.
ALTER TABLE sessions DROP CONSTRAINT IF EXISTS chk_sessions_csrf_token_nonempty;
ALTER TABLE sessions ALTER COLUMN csrf_token SET DEFAULT '';
ALTER TABLE sessions ALTER COLUMN csrf_token DROP NOT NULL;

-- +goose Down
-- Restore the pre-00007 invariant exactly. Sessions created by the new
-- binary store no csrf_token, and sessions from the old binary hold a
-- plaintext token at rest; neither can be carried back safely, so ALL
-- sessions are revoked (everyone logs in again after rollback) and the
-- nonempty constraint + NOT NULL are reinstalled with no default, exactly
-- as 00001 defined them. No plaintext token survives this Down.
DELETE FROM sessions;
ALTER TABLE sessions ALTER COLUMN csrf_token SET NOT NULL;
ALTER TABLE sessions ALTER COLUMN csrf_token DROP DEFAULT;
ALTER TABLE sessions ADD CONSTRAINT chk_sessions_csrf_token_nonempty CHECK (BTRIM(csrf_token) <> '');
