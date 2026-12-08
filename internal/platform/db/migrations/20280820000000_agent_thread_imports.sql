-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agent_threads ADD COLUMN imported boolean NOT NULL DEFAULT false;
ALTER TABLE space_agent_threads ADD COLUMN import_done_at timestamptz;
ALTER TABLE space_agent_threads ADD CONSTRAINT space_agent_threads_import
    CHECK ((NOT imported OR NOT main) AND (import_done_at IS NULL OR imported));

ALTER TABLE space_agent_leases ALTER COLUMN message_id DROP NOT NULL;
ALTER TABLE space_agent_leases ADD COLUMN import boolean NOT NULL DEFAULT false;
ALTER TABLE space_agent_leases ADD CONSTRAINT space_agent_leases_import CHECK (import = (message_id IS NULL));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DELETE FROM space_agent_leases WHERE import;
ALTER TABLE space_agent_leases DROP CONSTRAINT space_agent_leases_import;
ALTER TABLE space_agent_leases DROP COLUMN import;
ALTER TABLE space_agent_leases ALTER COLUMN message_id SET NOT NULL;
ALTER TABLE space_agent_threads DROP CONSTRAINT space_agent_threads_import;
ALTER TABLE space_agent_threads DROP COLUMN import_done_at;
ALTER TABLE space_agent_threads DROP COLUMN imported;
