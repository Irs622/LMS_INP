-- +goose Up
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS avatar_storage_key TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE users
    DROP COLUMN IF EXISTS avatar_storage_key;
