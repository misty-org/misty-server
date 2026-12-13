-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations ALTER COLUMN created_by_user_id DROP NOT NULL;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_created_by_user_id_fkey;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_created_by_user_id_fkey
    FOREIGN KEY (created_by_user_id) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE space_messages DROP CONSTRAINT IF EXISTS space_messages_sender_user_id_fkey;
ALTER TABLE space_messages ADD CONSTRAINT space_messages_sender_user_id_fkey
    FOREIGN KEY (sender_user_id) REFERENCES users(id) ON DELETE RESTRICT;

ALTER TABLE space_conversations ADD COLUMN IF NOT EXISTS agent_removed_at timestamptz;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_agent_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_agent_check CHECK (
    (kind = 'agent') = (agent_id IS NOT NULL)
    OR (kind = 'agent' AND agent_id IS NULL AND audience = 'single' AND agent_removed_at IS NOT NULL));
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_agent_removed;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_agent_removed
    CHECK (agent_removed_at IS NULL OR agent_id IS NULL);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_agent_removed_keeps_singles() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE space_conversations c
       SET agent_id = NULL, agent_removed_at = now(), updated_at = now()
     WHERE c.space_id = OLD.space_id AND c.agent_id = OLD.agent_id AND c.audience = 'single'
       AND c.created_by_user_id IS NOT NULL AND c.created_by_user_id <> OLD.owner_user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS space_agent_removed_keeps_singles ON space_agents;
CREATE TRIGGER space_agent_removed_keeps_singles BEFORE DELETE ON space_agents
    FOR EACH ROW EXECUTE FUNCTION misty_space_agent_removed_keeps_singles();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left_channels() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
    DELETE FROM space_conversations c
     WHERE c.space_id = OLD.space_id AND c.audience = 'single' AND c.created_by_user_id = OLD.user_id;
    UPDATE space_conversations c
       SET left_user_id = (SELECT u.id FROM users u WHERE u.id = OLD.user_id), left_at = now(), direct_key = NULL,
           updated_at = now()
     WHERE c.space_id = OLD.space_id AND c.audience = 'direct' AND c.left_at IS NULL
       AND (OLD.user_id = ANY(string_to_array(c.direct_key, ':'))
            OR EXISTS (SELECT 1 FROM space_conversation_members cm
                        WHERE cm.conversation_id = c.id AND cm.user_id = OLD.user_id));
    DELETE FROM space_conversation_members cm USING space_conversations c
     WHERE cm.conversation_id = c.id AND c.space_id = OLD.space_id AND cm.user_id = OLD.user_id;
    DELETE FROM space_conversations c
     WHERE c.space_id = OLD.space_id AND c.audience IN ('direct', 'single')
       AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id = c.id);
    RETURN OLD;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
