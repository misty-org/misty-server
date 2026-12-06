-- +goose Up
-- Memory per Project and per agent (misty/docs/plans/projects-redesign.md, step 7). A Project's memory, gathered from
-- every member's agents, and each agent's own memory beside it are folders of files, one folder per person, each file
-- sealed with the Project's memory key and named by an opaque token the devices derive, so the server keeps neither
-- the words nor the topics. Every member may read and write every folder; each write names the version it read.
-- This replaces the Space-wide agent memory, which the server could read.
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS space_agent_memory;
DROP TRIGGER IF EXISTS space_agents_forget_memory ON space_agents;
DROP FUNCTION IF EXISTS misty_forget_space_agent_memory();
DROP FUNCTION IF EXISTS misty_forget_conversation_agent_memory() CASCADE;

CREATE TABLE project_memory (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    agent_id text NOT NULL DEFAULT '' CHECK (octet_length(agent_id) <= 200),
    person_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (name ~ '^[0-9a-f]{64}$'),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 300000),
    version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
    updated_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, agent_id, person_user_id, name)
);
CREATE INDEX project_memory_updated_by ON project_memory(updated_by);
CREATE INDEX project_memory_person ON project_memory(person_user_id);

ALTER TABLE project_memory ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_memory FORCE ROW LEVEL SECURITY;
CREATE POLICY project_memory_service ON project_memory USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_memory TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_memory;
