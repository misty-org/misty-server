-- +goose Up
SELECT set_config('app.rls_mode','service',true);

-- Keep the old column for older tools doing INSERTs. It is attribution,
-- never a grant, and deletion of either the creator or their membership
-- no longer cascades through the agent, channel, thread or memory.
ALTER TABLE space_agents DROP CONSTRAINT space_agents_pkey;
ALTER TABLE space_agents ADD PRIMARY KEY USING INDEX space_agents_space_agent;
ALTER TABLE space_agents
    DROP CONSTRAINT IF EXISTS space_agents_space_id_owner_user_id_fkey,
    DROP CONSTRAINT IF EXISTS space_agents_owner_user_id_fkey,
    ALTER COLUMN owner_user_id DROP NOT NULL,
    ADD FOREIGN KEY (owner_user_id) REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN private_viewer_id text,
    ADD FOREIGN KEY (space_id,private_viewer_id) REFERENCES space_members(space_id,user_id)
        ON DELETE SET NULL (private_viewer_id);
COMMENT ON COLUMN space_agents.owner_user_id IS 'Historical creator attribution only. The Space owns the definition.';
UPDATE space_agents SET private_viewer_id=owner_user_id WHERE visibility='private';
ALTER TABLE space_agents ADD CONSTRAINT public_has_no_private_viewer CHECK (visibility='private' OR private_viewer_id IS NULL);

-- +goose StatementBegin
CREATE FUNCTION misty_agent_initial_private_viewer() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.visibility='private' THEN NEW.private_viewer_id := NEW.owner_user_id; END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_agents_initial_private_viewer BEFORE INSERT ON space_agents
    FOR EACH ROW EXECUTE FUNCTION misty_agent_initial_private_viewer();

DROP POLICY IF EXISTS space_agents_members ON space_agents;
CREATE POLICY space_agents_members ON space_agents
    USING (misty_rls_is_service() OR (misty_is_space_member(space_id)
        AND (visibility='public' OR private_viewer_id=misty_rls_user_id())))
    WITH CHECK (misty_rls_is_service());

ALTER TABLE space_conversations DROP CONSTRAINT space_conversations_agent_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_agent_check CHECK (
    (kind='agent') = (agent_id IS NOT NULL)
    OR (kind='agent' AND agent_id IS NULL AND agent_removed_at IS NOT NULL));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_agent_removed_keeps_singles() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_agent_leases l USING space_agent_threads t,space_conversations c
      WHERE l.thread_id=t.id AND t.channel_id=c.id AND c.space_id=OLD.space_id AND c.agent_id=OLD.agent_id;
    DELETE FROM space_agent_queue q USING space_agent_threads t,space_conversations c
      WHERE q.thread_id=t.id AND t.channel_id=c.id AND c.space_id=OLD.space_id AND c.agent_id=OLD.agent_id;
    UPDATE space_conversations SET agent_id=NULL,agent_removed_at=now(),updated_at=now()
      WHERE space_id=OLD.space_id AND agent_id=OLD.agent_id;
    RETURN OLD;
END $$;

CREATE FUNCTION misty_member_revoke_agent_execution() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_agent_leases l USING space_agent_threads t
      WHERE t.space_id=OLD.space_id AND t.id=l.thread_id AND l.user_id=OLD.user_id;
    DELETE FROM space_agent_queue WHERE space_id=OLD.space_id AND sender_user_id=OLD.user_id;
    UPDATE space_agent_threads SET session_scope=NULL WHERE space_id=OLD.space_id AND session_by=OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_member_revoke_agent_execution AFTER DELETE ON space_members
    FOR EACH ROW EXECUTE FUNCTION misty_member_revoke_agent_execution();

-- +goose Down
-- Restoring cascading deletion would delete history and cannot be automated.
SELECT 1;
