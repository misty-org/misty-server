-- +goose Up
SELECT set_config('app.rls_mode','service',true);
-- A publication is immutable. No reference to a session, prompt, private
-- instructions or user credentials ever follows it into a destination.
CREATE TABLE agent_publications(
 id text PRIMARY KEY,
 source_id text NOT NULL REFERENCES personal_agent_identities(id) ON DELETE CASCADE,
 revision bigint NOT NULL CHECK(revision>0),
 name text NOT NULL CHECK(char_length(name) BETWEEN 1 AND 80),
 instructions bytea NOT NULL,
 engine_id text NOT NULL CHECK(engine_id='claude'),
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE agent_installations(
 id text PRIMARY KEY,
 publication_id text NOT NULL REFERENCES agent_publications(id) ON DELETE CASCADE,
 space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
 project_id text REFERENCES space_projects(id) ON DELETE CASCADE,
 owner_consent text,
 space_consent text,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','installed','declined')),
 installed_id text,
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK ((state='installed')=(installed_id IS NOT NULL))
);
CREATE UNIQUE INDEX single_installation_scope ON agent_installations(publication_id,space_id,COALESCE(project_id,'')) WHERE state<>'declined';
CREATE INDEX agent_installations_by_space ON agent_installations(space_id,created_at);
CREATE INDEX agent_publications_by_identity ON agent_publications(source_id,created_at);
ALTER TABLE agent_publications ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_publications FORCE ROW LEVEL SECURITY;
ALTER TABLE agent_installations ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_installations FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON agent_publications USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
CREATE POLICY service_only ON agent_installations USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
  GRANT SELECT,INSERT,UPDATE,DELETE ON agent_publications,agent_installations TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
