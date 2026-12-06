-- +goose Up
-- Agents talk to agents (misty/docs/plans/projects-redesign.md, step 8, D15). A message goes from one agent of a
-- Project to another of the same Project, sealed with the Project's key, so the server relays and logs bytes it can't
-- read. The server stamps who sent it (the agent, and the member who ran it), caps how far one message can cause
-- another (two hops), caps each pair of agents' rate, and wakes nobody: by default a message waits in the inbox, and
-- an agent's maker may let messages wake it (allow_wake), which the recipient's own Misty decides on.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agents ADD COLUMN allow_wake boolean NOT NULL DEFAULT false;

CREATE TABLE project_agent_messages (
    id bigserial PRIMARY KEY,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    from_agent_id text NOT NULL,
    from_user_id text NOT NULL,
    to_agent_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 8192),
    hop integer NOT NULL CHECK (hop BETWEEN 0 AND 2),
    caused_by bigint REFERENCES project_agent_messages(id) ON DELETE SET NULL,
    read_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (from_agent_id <> to_agent_id)
);
CREATE INDEX project_agent_messages_inbox ON project_agent_messages(project_id, to_agent_id, id);
CREATE INDEX project_agent_messages_pair ON project_agent_messages(project_id, from_agent_id, to_agent_id, created_at);

ALTER TABLE project_agent_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_agent_messages FORCE ROW LEVEL SECURITY;
CREATE POLICY project_agent_messages_service ON project_agent_messages
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_agent_messages TO misty_app;
        GRANT USAGE ON SEQUENCE project_agent_messages_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_agent_messages;
ALTER TABLE space_agents DROP COLUMN IF EXISTS allow_wake;
