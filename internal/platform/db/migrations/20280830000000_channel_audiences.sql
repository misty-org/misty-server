-- +goose Up
-- A channel keeps its kind (text, voice, agent) and gains an audience (plans/agents-t3-code-herdr.md, step 3): the
-- Space's (Group, voice, Multi: every member, roles and channel overrides apply), single (an agent channel only its
-- maker reads) or direct (a text channel between exactly two people). Single and direct channels are private by
-- membership alone: no role, no override and no administrator or owner reads them. Each member places a single or
-- direct channel in their own sidebar. When someone leaves, their single channels go and the other person keeps a
-- direct chat, marked that they left. The old in-Space dm kind becomes text/direct. Every Space member may make
-- single agent channels and start direct chats by default; approving an agent's actions is a channel permission of
-- its own. A Multi channel's agent is the Space's, so an agent behind one is made public.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations
    ADD COLUMN IF NOT EXISTS audience text,
    ADD COLUMN IF NOT EXISTS left_user_id text REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS left_at timestamptz;
ALTER TABLE space_conversation_members
    ADD COLUMN IF NOT EXISTS category_id text REFERENCES space_channel_categories(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS position integer NOT NULL DEFAULT 0;

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM space_conversations WHERE NOT visible_to_space AND kind <> 'dm') THEN
        RAISE EXCEPTION 'space_conversations holds private channels that are no direct message';
    END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_dm_private;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_kind_check;

DELETE FROM space_conversations c
 WHERE c.kind = 'dm'
   AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id = c.id);

UPDATE space_conversations SET audience = CASE WHEN kind = 'dm' THEN 'direct' ELSE 'space' END WHERE audience IS NULL;

UPDATE space_conversations c
   SET left_user_id = gone.user_id, left_at = now(), direct_key = NULL
  FROM (SELECT d.id, other.user_id
          FROM space_conversations d
          CROSS JOIN LATERAL unnest(string_to_array(d.direct_key, ':')) AS other(user_id)
         WHERE d.kind = 'dm' AND d.direct_key IS NOT NULL
           AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm
                            WHERE cm.conversation_id = d.id AND cm.user_id = other.user_id)
           AND EXISTS (SELECT 1 FROM users u WHERE u.id = other.user_id)) gone
 WHERE c.id = gone.id;

UPDATE space_conversations SET kind = 'text' WHERE kind = 'dm';

UPDATE space_conversation_members cm
   SET category_id = c.category_id, position = c.position
  FROM space_conversations c
 WHERE cm.conversation_id = c.id AND c.audience <> 'space';
UPDATE space_conversations SET category_id = NULL, position = 0 WHERE audience <> 'space';

ALTER TABLE space_conversations ALTER COLUMN audience SET DEFAULT 'space';
ALTER TABLE space_conversations ALTER COLUMN audience SET NOT NULL;
ALTER TABLE space_conversations
    ADD CONSTRAINT space_conversations_kind_check CHECK (kind IN ('text', 'voice', 'agent')),
    ADD CONSTRAINT space_conversations_audience_check CHECK (audience IN ('space', 'single', 'direct')),
    ADD CONSTRAINT space_conversations_audience_visible CHECK (visible_to_space = (audience = 'space')),
    ADD CONSTRAINT space_conversations_single_agent CHECK (audience <> 'single' OR kind = 'agent'),
    ADD CONSTRAINT space_conversations_direct_text CHECK (audience <> 'direct' OR (kind = 'text' AND agent_id IS NULL)),
    ADD CONSTRAINT space_conversations_direct_key_audience CHECK (direct_key IS NULL OR audience = 'direct'),
    ADD CONSTRAINT space_conversations_left_at CHECK (left_user_id IS NULL OR left_at IS NOT NULL),
    ADD CONSTRAINT space_conversations_left_direct CHECK (left_at IS NULL OR audience = 'direct'),
    ADD CONSTRAINT space_conversations_private_placement CHECK (audience = 'space' OR category_id IS NULL);
CREATE INDEX IF NOT EXISTS space_conversations_private_owner
    ON space_conversations(space_id, created_by_user_id) WHERE audience = 'single';
CREATE INDEX IF NOT EXISTS space_conversation_members_user
    ON space_conversation_members(user_id, conversation_id);

UPDATE space_roles SET permissions = array_append(permissions, 'channels.create_single'), updated_at = now()
 WHERE is_default AND NOT ('channels.create_single' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'direct.start'), updated_at = now()
 WHERE is_default AND NOT ('direct.start' = ANY(permissions));

UPDATE space_agents a SET visibility = 'public'
 WHERE a.visibility = 'private'
   AND EXISTS (SELECT 1 FROM space_conversations c
                WHERE c.space_id = a.space_id AND c.agent_id = a.agent_id AND c.audience = 'space');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left_channels() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
    DELETE FROM space_conversations c
     WHERE c.space_id = OLD.space_id AND c.audience = 'single' AND c.created_by_user_id = OLD.user_id;
    UPDATE space_conversations c
       SET left_user_id = OLD.user_id, left_at = now(), direct_key = NULL, updated_at = now()
     WHERE c.space_id = OLD.space_id AND c.audience = 'direct' AND c.left_at IS NULL
       AND EXISTS (SELECT 1 FROM space_conversation_members cm
                    WHERE cm.conversation_id = c.id AND cm.user_id = OLD.user_id);
    DELETE FROM space_conversation_members cm USING space_conversations c
     WHERE cm.conversation_id = c.id AND c.space_id = OLD.space_id AND cm.user_id = OLD.user_id;
    DELETE FROM space_conversations c
     WHERE c.space_id = OLD.space_id AND c.audience = 'direct'
       AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id = c.id);
    RETURN OLD;
END $$;
-- +goose StatementEnd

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
    SELECT c.space_id, c.kind, c.audience, c.agent_id INTO conversation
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
    IF EXISTS (SELECT 1 FROM spaces s WHERE s.id = conversation.space_id AND s.require_second_factor)
       AND NOT EXISTS (SELECT 1 FROM account_second_factors f
                        WHERE f.user_id = candidate_user_id AND f.confirmed_at IS NOT NULL) THEN
        RETURN false;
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
    IF conversation.audience <> 'space' THEN
        RETURN (member_role = 'owner' OR is_administrator OR base_read) AND EXISTS (
            SELECT 1 FROM space_conversation_members cm
             WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id);
    END IF;
    IF member_role = 'owner' OR is_administrator THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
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
