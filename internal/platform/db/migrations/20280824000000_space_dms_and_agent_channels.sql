-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agents DROP CONSTRAINT IF EXISTS space_agents_project_id_fkey;
ALTER TABLE space_agents ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE space_agents ADD CONSTRAINT space_agents_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES space_projects(id) ON DELETE SET NULL;

ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_kind_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_kind_check
    CHECK (kind IN ('text', 'voice', 'agent', 'dm'));
ALTER TABLE space_conversations ADD COLUMN IF NOT EXISTS direct_key text;
CREATE UNIQUE INDEX IF NOT EXISTS space_conversations_direct_key
    ON space_conversations(space_id, direct_key) WHERE direct_key IS NOT NULL;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_dm_private;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_dm_private
    CHECK (kind <> 'dm' OR (NOT visible_to_space AND agent_id IS NULL));

ALTER TABLE space_conversation_members ADD COLUMN IF NOT EXISTS hidden_at timestamptz;

UPDATE space_agent_threads SET open = true WHERE NOT open;
DROP TABLE IF EXISTS space_agent_thread_members;

CREATE TABLE IF NOT EXISTS space_key_state (
    space_id text PRIMARY KEY REFERENCES spaces(id) ON DELETE CASCADE,
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    min_epoch bigint NOT NULL DEFAULT 0 CHECK (min_epoch >= 0),
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    rotation_pending boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS space_mls_messages (
    id bigserial PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('commit', 'history')),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sender_user_id text NOT NULL,
    sender_device_id text NOT NULL,
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS space_mls_messages_space_idx ON space_mls_messages(space_id, id);

CREATE TABLE IF NOT EXISTS space_mls_welcomes (
    id bigserial PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS space_mls_welcomes_target_idx ON space_mls_welcomes(space_id, user_id, device_id, id);

-- +goose StatementBegin
DO $$
DECLARE
    item text;
BEGIN
    FOREACH item IN ARRAY ARRAY['space_key_state', 'space_mls_messages', 'space_mls_welcomes'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', item);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', item);
        EXECUTE format('DROP POLICY IF EXISTS %I ON %I', item || '_service', item);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())',
            item || '_service', item);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', item);
        END IF;
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT USAGE ON SEQUENCE space_mls_messages_id_seq TO misty_app;
        GRANT USAGE ON SEQUENCE space_mls_welcomes_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left_channels() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
    DELETE FROM space_conversation_members cm USING space_conversations c
     WHERE cm.conversation_id = c.id AND c.space_id = OLD.space_id AND cm.user_id = OLD.user_id;
    UPDATE space_key_state
       SET min_epoch = GREATEST(min_epoch, epoch + 1), rotation_pending = true, updated_at = now()
     WHERE space_id = OLD.space_id;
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
    IF conversation.kind = 'dm' THEN
        RETURN EXISTS (
            SELECT 1 FROM space_conversation_members cm
             WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id
        );
    END IF;
    IF NOT conversation.visible_to_space AND NOT EXISTS (
        SELECT 1 FROM space_conversation_members cm
         WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id) THEN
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

-- +goose Down
SELECT 1;
