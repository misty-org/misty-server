-- +goose Up
ALTER TABLE spaces ADD COLUMN general_channel_name text NOT NULL DEFAULT 'general';

-- +goose Down
ALTER TABLE spaces DROP COLUMN IF EXISTS general_channel_name;
