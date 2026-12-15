-- +goose Up
SELECT set_config('app.rls_mode','service',true);
CREATE TABLE personal_agent_identities(
 id text PRIMARY KEY CHECK(id ~ '^personal_agent_[0-9a-f-]{36}$'),
 domain_id text NOT NULL REFERENCES security_domains(id) ON DELETE CASCADE,
 owner_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 name text NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),
 instructions bytea NOT NULL,
 engine_id text NOT NULL CHECK(engine_id='claude'),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(domain_id,id,owner_id)
);
CREATE INDEX personal_agent_identities_owner ON personal_agent_identities(owner_id,created_at);
ALTER TABLE personal_agent_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE personal_agent_identities FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON personal_agent_identities USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());

-- The existing lease, queue, turn and decision machinery stays common.
-- A personal thread is never bound to (or discoverable from) a Space.
ALTER TABLE space_agent_threads
 DROP CONSTRAINT space_agent_threads_channel_id_fkey,
 ADD COLUMN personal_agent_id text;
ALTER TABLE space_agent_threads
 ADD COLUMN space_channel_ref text GENERATED ALWAYS AS (CASE WHEN personal_agent_id IS NULL THEN channel_id END) STORED,
 ADD CONSTRAINT personal_thread_coordinates CHECK(personal_agent_id IS NULL OR (personal_agent_id=channel_id AND main AND NOT imported)),
 ADD FOREIGN KEY (space_id,personal_agent_id,maker_user_id)
 REFERENCES personal_agent_identities(domain_id,id,owner_id) ON DELETE CASCADE;
ALTER TABLE space_agent_threads ADD FOREIGN KEY (space_channel_ref) REFERENCES space_conversations(id) ON DELETE CASCADE;
CREATE INDEX space_agent_threads_shared_channel ON space_agent_threads(space_channel_ref) WHERE space_channel_ref IS NOT NULL;

-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
  GRANT SELECT,INSERT,UPDATE,DELETE ON personal_agent_identities TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Retain private data. Older binaries cannot authorize personal domains.
SELECT 1;
