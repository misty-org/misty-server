-- +goose Up
-- Channels have a kind (misty/docs/plans/agent-channels.md, step 1): text, voice or agent. An agent channel
-- names one agent of a Project, and only that Project's members read it, whatever the channel's permissions
-- say; owners and moderators outside the Project still manage it and see its name. Removing the agent
-- removes its channels.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_kind_check,
  DROP CONSTRAINT IF EXISTS space_conversations_voice_kind_check,
  DROP CONSTRAINT IF EXISTS space_conversations_category_kind_check,
  ADD COLUMN agent_id text;

UPDATE space_conversations SET kind = CASE WHEN voice THEN 'voice' ELSE 'text' END;

ALTER TABLE space_conversations
  DROP COLUMN voice,
  ALTER COLUMN kind SET DEFAULT 'text',
  ADD CONSTRAINT space_conversations_kind_check CHECK (kind IN ('text', 'voice', 'agent')),
  ADD CONSTRAINT space_conversations_agent_check CHECK ((kind = 'agent') = (agent_id IS NOT NULL)),
  ADD CONSTRAINT space_conversations_agent_fk FOREIGN KEY (space_id, agent_id)
    REFERENCES space_agents(space_id, agent_id) ON DELETE CASCADE;
CREATE INDEX space_conversations_agent ON space_conversations(space_id, agent_id) WHERE agent_id IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_can_read_space_conversation(candidate_conversation_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
AS $$
DECLARE
    conversation record;
    member_role text;
    everyone_role_id uuid;
    held_role_ids uuid[];
    is_administrator boolean;
    base_read boolean;
BEGIN
    IF candidate_conversation_id IS NULL OR candidate_user_id IS NULL THEN
        RETURN false;
    END IF;
    SELECT c.space_id, c.kind, c.visible_to_space, c.agent_id INTO conversation
      FROM space_conversations c JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
     WHERE c.id = candidate_conversation_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    SELECT sm.role INTO member_role FROM space_members sm
     WHERE sm.space_id = conversation.space_id AND sm.user_id = candidate_user_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF NOT conversation.visible_to_space AND NOT EXISTS (
        SELECT 1 FROM space_conversation_members cm
         WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id) THEN
        RETURN false;
    END IF;
    IF conversation.kind = 'agent' AND NOT EXISTS (
        SELECT 1 FROM space_agents a
          JOIN project_members pm ON pm.project_id = a.project_id AND pm.user_id = candidate_user_id
          JOIN space_projects p ON p.id = a.project_id AND p.archived_at IS NULL
         WHERE a.space_id = conversation.space_id AND a.agent_id = conversation.agent_id) THEN
        RETURN false;
    END IF;
    IF member_role = 'owner' THEN
        RETURN true;
    END IF;
    SELECT r.id INTO everyone_role_id FROM space_roles r
     WHERE r.space_id = conversation.space_id AND r.is_default;
    SELECT COALESCE(array_agg(r.id), '{}'::uuid[]),
           COALESCE(bool_or('administrator' = ANY(r.permissions)), false),
           COALESCE(bool_or('messages.read' = ANY(r.permissions)), false) OR everyone_role_id IS NULL
      INTO held_role_ids, is_administrator, base_read
      FROM space_roles r
     WHERE r.space_id = conversation.space_id AND (r.is_default OR EXISTS (
         SELECT 1 FROM space_member_roles mr
          WHERE mr.space_id = r.space_id AND mr.user_id = candidate_user_id AND mr.role_id = r.id));
    IF is_administrator THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    RETURN base_read;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
