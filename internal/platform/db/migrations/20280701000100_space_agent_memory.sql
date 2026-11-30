-- +goose Up
-- An agent's memory, kept beside its definition: MEMORY.md, its index, and one Markdown file per
-- topic, each at most 256 KiB. The running engine writes it through Misty's memory tools on
-- whichever member's computer runs the agent; every member who sees the agent reads and writes it,
-- and the last write wins. It goes with the agent.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_agent_memory (
  space_id text NOT NULL,
  agent_id text NOT NULL,
  name text NOT NULL CHECK (name = 'MEMORY.md' OR name ~ '^[a-z0-9][a-z0-9-]{0,62}\.md$'),
  content text NOT NULL CHECK (octet_length(content) <= 262144),
  updated_at timestamptz NOT NULL DEFAULT now(),
  updated_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  PRIMARY KEY (space_id, agent_id, name),
  FOREIGN KEY (space_id, agent_id) REFERENCES space_agents(space_id, agent_id) ON DELETE CASCADE
);
CREATE INDEX space_agent_memory_updated_by_idx ON space_agent_memory(updated_by);

ALTER TABLE space_agent_memory ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_agent_memory FORCE ROW LEVEL SECURITY;
CREATE POLICY space_agent_memory_members ON space_agent_memory
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_agent_memory TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_agent_memory;
