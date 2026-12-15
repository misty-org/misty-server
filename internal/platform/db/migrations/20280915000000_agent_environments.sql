-- +goose Up
SELECT set_config('app.rls_mode','service',true);

-- Absence is the legacy, comparison-only state. Disabling a grant keeps a
-- tombstone, so an old host cannot execute the thread in legacy mode.
CREATE TABLE space_agent_environments (
    thread_id text PRIMARY KEY REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    agent_id text NOT NULL,
    agent_revision bigint NOT NULL,
    revision bigint NOT NULL CHECK(revision>0),
    enabled boolean NOT NULL,
    audience_digest text NOT NULL,
    artifact_id text,
    artifact_version bigint,
    artifact_digest text,
    reviewed_by text NOT NULL,
    reviewed_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((artifact_id IS NULL AND artifact_version IS NULL AND artifact_digest IS NULL) OR
           (enabled AND artifact_id IS NOT NULL AND artifact_version IS NOT NULL AND artifact_version>0 AND artifact_digest IS NOT NULL))
);
ALTER TABLE space_agent_environments ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_agent_environments FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON space_agent_environments USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
ALTER TABLE space_agent_leases ADD COLUMN host_required boolean NOT NULL DEFAULT false;
UPDATE space_agent_leases l SET host_required=true FROM device_presence p WHERE p.user_id=l.user_id AND p.connection_id=l.connection_id AND p.role='host';
ALTER TABLE space_agent_queue ADD COLUMN environment_scope text NOT NULL DEFAULT '';

-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
    GRANT SELECT,INSERT,UPDATE,DELETE ON space_agent_environments TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- An automatic downgrade would silently re-enable revoked threads.
SELECT 1;
