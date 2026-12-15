-- +goose Up
SELECT set_config('app.rls_mode','service',true);

-- A generation changes when even one participant reconnects. No speech,
-- track metadata, member list or written notes are stored in these tables.
CREATE TABLE voice_agent_rosters (
    channel_id text PRIMARY KEY REFERENCES space_conversations(id) ON DELETE CASCADE,
    digest text NOT NULL,
    generation uuid NOT NULL UNIQUE
);
CREATE TABLE voice_agent_consents (
    generation uuid NOT NULL REFERENCES voice_agent_rosters(generation) ON DELETE CASCADE,
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK(revision>0),
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purpose text NOT NULL CHECK(purpose IN ('notes','capture','screen')),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY(generation,thread_id,user_id,purpose)
);
ALTER TABLE voice_agent_rosters ENABLE ROW LEVEL SECURITY;
ALTER TABLE voice_agent_rosters FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON voice_agent_rosters USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
ALTER TABLE voice_agent_consents ENABLE ROW LEVEL SECURITY;
ALTER TABLE voice_agent_consents FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON voice_agent_consents USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
    GRANT SELECT,INSERT,UPDATE,DELETE ON voice_agent_rosters, voice_agent_consents TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE voice_agent_consents;
DROP TABLE voice_agent_rosters;
