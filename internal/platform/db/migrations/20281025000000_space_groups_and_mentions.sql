-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_audience_check;
ALTER TABLE space_conversations
    ADD CONSTRAINT space_conversations_audience_check CHECK (audience IN ('space', 'single', 'direct', 'group'));

ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_group_text;
ALTER TABLE space_conversations
    ADD CONSTRAINT space_conversations_group_text CHECK (audience <> 'group' OR (kind = 'text' AND agent_id IS NULL));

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
     WHERE c.space_id = OLD.space_id AND c.audience IN ('direct', 'single', 'group')
       AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id = c.id);
    RETURN OLD;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
