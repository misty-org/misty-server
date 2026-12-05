-- +goose Up
-- Agents in Spaces (misty/docs/plans/agent-membership.md):
-- an agent's definition carries its kit (the registry's skills, plugins and MCP servers, and its connectors by
-- name; never a model); its memory is one folder per person, in its Space or in a group DM it was brought into,
-- each file versioned so a stale write is refused; a message may be the reply of an agent, run by the member
-- whose mention asked it, keeping the agent's name and face after the agent is gone; and making agents in a
-- shared Space is a permission of its own, on for everyone by default.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agents
    ADD COLUMN skills jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN plugins jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN mcp_servers jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN connectors jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD CONSTRAINT space_agents_skills_check CHECK (jsonb_typeof(skills) = 'array' AND octet_length(skills::text) <= 16384),
    ADD CONSTRAINT space_agents_plugins_check CHECK (jsonb_typeof(plugins) = 'array' AND octet_length(plugins::text) <= 16384),
    ADD CONSTRAINT space_agents_mcp_servers_check CHECK (jsonb_typeof(mcp_servers) = 'array' AND octet_length(mcp_servers::text) <= 16384),
    ADD CONSTRAINT space_agents_connectors_check CHECK (jsonb_typeof(connectors) = 'array' AND octet_length(connectors::text) <= 16384);
UPDATE space_agents SET engine_model = '', reasoning_effort = '';

ALTER TABLE space_agent_memory DROP CONSTRAINT space_agent_memory_pkey;
ALTER TABLE space_agent_memory DROP CONSTRAINT IF EXISTS space_agent_memory_space_id_agent_id_fkey;
ALTER TABLE space_agent_memory
    ADD COLUMN conversation_id text NOT NULL DEFAULT '',
    ADD COLUMN person_user_id text REFERENCES users(id) ON DELETE CASCADE,
    ADD COLUMN version bigint NOT NULL DEFAULT 1 CHECK (version >= 1);
UPDATE space_agent_memory SET person_user_id = updated_by;
ALTER TABLE space_agent_memory ALTER COLUMN person_user_id SET NOT NULL;
ALTER TABLE space_agent_memory ADD PRIMARY KEY (space_id, agent_id, conversation_id, person_user_id, name);
CREATE INDEX space_agent_memory_person_idx ON space_agent_memory(person_user_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_forget_space_agent_memory() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_agent_memory WHERE space_id = OLD.space_id AND agent_id = OLD.agent_id AND conversation_id = '';
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_agents_forget_memory AFTER DELETE ON space_agents
    FOR EACH ROW EXECUTE FUNCTION misty_forget_space_agent_memory();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_forget_conversation_agent_memory() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_agent_memory WHERE conversation_id = OLD.conversation_id AND agent_id = OLD.agent_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_conversation_agents_forget_memory AFTER DELETE ON space_conversation_agents
    FOR EACH ROW EXECUTE FUNCTION misty_forget_conversation_agent_memory();

ALTER TABLE space_messages
    ADD COLUMN agent_author jsonb CHECK (agent_author IS NULL OR (jsonb_typeof(agent_author) = 'object' AND octet_length(agent_author::text) <= 65536));
CREATE INDEX space_messages_agent_author_idx ON space_messages ((agent_author->>'agent_id')) WHERE agent_author IS NOT NULL;

UPDATE space_roles SET permissions = array_append(permissions, 'agents.make'), updated_at = now()
    WHERE is_default AND NOT ('agents.make' = ANY(permissions));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
UPDATE space_roles SET permissions = array_remove(permissions, 'agents.make');
DROP INDEX IF EXISTS space_messages_agent_author_idx;
ALTER TABLE space_messages DROP COLUMN IF EXISTS agent_author;
DROP TRIGGER IF EXISTS space_conversation_agents_forget_memory ON space_conversation_agents;
DROP FUNCTION IF EXISTS misty_forget_conversation_agent_memory();
DROP TRIGGER IF EXISTS space_agents_forget_memory ON space_agents;
DROP FUNCTION IF EXISTS misty_forget_space_agent_memory();
DROP INDEX IF EXISTS space_agent_memory_person_idx;
ALTER TABLE space_agent_memory DROP CONSTRAINT space_agent_memory_pkey;
DELETE FROM space_agent_memory WHERE conversation_id <> '';
DELETE FROM space_agent_memory a USING space_agent_memory b
    WHERE a.space_id = b.space_id AND a.agent_id = b.agent_id AND a.name = b.name AND a.updated_at < b.updated_at;
ALTER TABLE space_agent_memory DROP COLUMN conversation_id, DROP COLUMN person_user_id, DROP COLUMN version;
ALTER TABLE space_agent_memory ADD PRIMARY KEY (space_id, agent_id, name);
ALTER TABLE space_agent_memory ADD CONSTRAINT space_agent_memory_space_id_agent_id_fkey
    FOREIGN KEY (space_id, agent_id) REFERENCES space_agents(space_id, agent_id) ON DELETE CASCADE;
ALTER TABLE space_agents
    DROP CONSTRAINT IF EXISTS space_agents_skills_check,
    DROP CONSTRAINT IF EXISTS space_agents_plugins_check,
    DROP CONSTRAINT IF EXISTS space_agents_mcp_servers_check,
    DROP CONSTRAINT IF EXISTS space_agents_connectors_check,
    DROP COLUMN IF EXISTS skills,
    DROP COLUMN IF EXISTS plugins,
    DROP COLUMN IF EXISTS mcp_servers,
    DROP COLUMN IF EXISTS connectors;
