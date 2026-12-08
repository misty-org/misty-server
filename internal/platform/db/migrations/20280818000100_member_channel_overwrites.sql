-- +goose Up
-- A channel's permissions can be set for one member as well as for a role, applied last as Discord applies them,
-- and go when that member leaves the Space. Reacting, pinning, starting threads and a voice channel's call
-- (joining, speaking, camera, screen share, muting others) become permissions of their own: everyone keeps the
-- ones every member had, pinning stays with the roles that manage messages, and muting with those that remove members.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversation_overwrites
    DROP CONSTRAINT space_conversation_overwrites_pkey,
    ALTER COLUMN role_id DROP NOT NULL,
    ADD COLUMN user_id text REFERENCES users(id) ON DELETE CASCADE,
    ADD CONSTRAINT space_conversation_overwrites_target_check CHECK ((role_id IS NULL) <> (user_id IS NULL)),
    ADD CONSTRAINT space_conversation_overwrites_role_key UNIQUE (conversation_id, role_id),
    ADD CONSTRAINT space_conversation_overwrites_user_key UNIQUE (conversation_id, user_id);
CREATE INDEX space_conversation_overwrites_user_idx ON space_conversation_overwrites(user_id) WHERE user_id IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left_channels() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_members_left_channels AFTER DELETE ON space_members
    FOR EACH ROW EXECUTE FUNCTION misty_space_member_left_channels();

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

UPDATE space_roles SET permissions = array_append(permissions, 'messages.react'), updated_at = now()
    WHERE is_default AND NOT ('messages.react' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'threads.create'), updated_at = now()
    WHERE is_default AND NOT ('threads.create' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'voice.connect'), updated_at = now()
    WHERE is_default AND NOT ('voice.connect' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'voice.speak'), updated_at = now()
    WHERE is_default AND NOT ('voice.speak' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'voice.video'), updated_at = now()
    WHERE is_default AND NOT ('voice.video' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'voice.screen'), updated_at = now()
    WHERE is_default AND NOT ('voice.screen' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'messages.pin'), updated_at = now()
    WHERE 'messages.manage' = ANY(permissions) AND NOT ('messages.pin' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'voice.mute'), updated_at = now()
    WHERE 'members.remove' = ANY(permissions) AND NOT ('voice.mute' = ANY(permissions));
UPDATE space_conversation_overwrites SET allow = array_append(allow, 'messages.pin')
    WHERE 'messages.manage' = ANY(allow) AND NOT ('messages.pin' = ANY(allow)) AND NOT ('messages.pin' = ANY(deny));
UPDATE space_conversation_overwrites SET deny = array_append(deny, 'messages.pin')
    WHERE 'messages.manage' = ANY(deny) AND NOT ('messages.pin' = ANY(deny)) AND NOT ('messages.pin' = ANY(allow));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

UPDATE space_conversation_overwrites SET allow = array_remove(array_remove(array_remove(array_remove(array_remove(
    array_remove(array_remove(array_remove(allow, 'messages.react'), 'threads.create'), 'messages.pin'), 'voice.connect'),
    'voice.speak'), 'voice.video'), 'voice.screen'), 'voice.mute'),
  deny = array_remove(array_remove(array_remove(array_remove(array_remove(
    array_remove(array_remove(array_remove(deny, 'messages.react'), 'threads.create'), 'messages.pin'), 'voice.connect'),
    'voice.speak'), 'voice.video'), 'voice.screen'), 'voice.mute');
UPDATE space_roles SET permissions = array_remove(array_remove(array_remove(array_remove(array_remove(
    array_remove(array_remove(array_remove(permissions, 'messages.react'), 'threads.create'), 'messages.pin'), 'voice.connect'),
    'voice.speak'), 'voice.video'), 'voice.screen'), 'voice.mute');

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

DROP TRIGGER IF EXISTS space_members_left_channels ON space_members;
DROP FUNCTION IF EXISTS misty_space_member_left_channels();
DELETE FROM space_conversation_overwrites WHERE user_id IS NOT NULL;
DROP INDEX IF EXISTS space_conversation_overwrites_user_idx;
ALTER TABLE space_conversation_overwrites
    DROP CONSTRAINT IF EXISTS space_conversation_overwrites_user_key,
    DROP CONSTRAINT IF EXISTS space_conversation_overwrites_role_key,
    DROP CONSTRAINT IF EXISTS space_conversation_overwrites_target_check,
    DROP COLUMN IF EXISTS user_id,
    ALTER COLUMN role_id SET NOT NULL,
    ADD PRIMARY KEY (conversation_id, role_id);
