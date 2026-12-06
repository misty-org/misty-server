-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE project_key_state ADD COLUMN generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0);
ALTER TABLE project_key_state ADD COLUMN generation_epoch bigint NOT NULL DEFAULT 0 CHECK (generation_epoch >= 0);
ALTER TABLE project_key_state ADD COLUMN restarted_from_epoch bigint NOT NULL DEFAULT 0 CHECK (restarted_from_epoch >= 0);
ALTER TABLE project_key_state ADD COLUMN restart_signature bytea CHECK (restart_signature IS NULL OR octet_length(restart_signature) = 64);

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE project_key_state DROP COLUMN IF EXISTS restart_signature, DROP COLUMN IF EXISTS restarted_from_epoch,
    DROP COLUMN IF EXISTS generation_epoch, DROP COLUMN IF EXISTS generation;
