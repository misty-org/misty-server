-- +goose Up
ALTER TABLE user_work_sync
    ADD COLUMN IF NOT EXISTS presets jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS workspace_overrides jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS automation_owners jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE user_work_sync
    DROP COLUMN IF EXISTS automation_owners,
    DROP COLUMN IF EXISTS workspace_overrides,
    DROP COLUMN IF EXISTS presets;
