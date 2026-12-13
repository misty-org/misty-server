-- +goose Up
-- Sessions are bound to a key the device holds (RFC 9449 DPoP, ES256). Every old session was unbound, so everyone
-- signs in again. A session ends 30 days after it was last used and 90 days after sign-in at the latest
-- (expires_at). A session made for a computer's agents host by a signed-in app is its own family (parent_hash),
-- with its own key and refresh token, and ends with the app's session. account_sign_in_keys holds the keys an
-- account has signed in with, so a sign-in from a new device can be told apart; it is no audit log. Deleting a
-- session row tells the API, realtime and collab at once (misty_space_control), however it was deleted. A Space
-- that requires a second factor is unreadable to a member without one, in SQL as in Go.
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM realtime_tickets;
DELETE FROM second_factor_challenges;
DELETE FROM device_sign_in_requests;
DELETE FROM sessions;

ALTER TABLE sessions
  ADD COLUMN IF NOT EXISTS dpop_jkt text NOT NULL CHECK (dpop_jkt ~ '^[A-Za-z0-9_-]{43}$'),
  ADD COLUMN IF NOT EXISTS client text NOT NULL DEFAULT 'desktop' CHECK (client IN ('desktop', 'phone', 'web', 'cli', 'host')),
  ADD COLUMN IF NOT EXISTS platform text NOT NULL DEFAULT '' CHECK (platform IN ('', 'macos', 'windows', 'linux', 'ios', 'android', 'web')),
  ADD COLUMN IF NOT EXISTS app_version text NOT NULL DEFAULT '' CHECK (char_length(app_version) <= 32),
  ADD COLUMN IF NOT EXISTS device_id text CHECK (device_id IS NULL OR device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  ADD COLUMN IF NOT EXISTS second_factor_at timestamptz,
  ADD COLUMN IF NOT EXISTS parent_hash text REFERENCES sessions(token_hash) ON DELETE CASCADE,
  ADD CONSTRAINT sessions_host_parent CHECK ((client = 'host') = (parent_hash IS NOT NULL));
CREATE INDEX IF NOT EXISTS sessions_user_jkt ON sessions(user_id, dpop_jkt);
CREATE INDEX IF NOT EXISTS sessions_parent ON sessions(parent_hash) WHERE parent_hash IS NOT NULL;

ALTER TABLE second_factor_challenges ADD COLUMN IF NOT EXISTS dpop_jkt text NOT NULL DEFAULT '';
ALTER TABLE device_sign_in_requests ADD COLUMN IF NOT EXISTS dpop_jkt text NOT NULL DEFAULT '';
ALTER TABLE realtime_tickets ADD COLUMN IF NOT EXISTS dpop_jkt text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS account_sign_in_keys (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  dpop_jkt text NOT NULL CHECK (dpop_jkt ~ '^[A-Za-z0-9_-]{43}$'),
  name text NOT NULL DEFAULT '' CHECK (char_length(name) <= 128),
  client text NOT NULL CHECK (client IN ('desktop', 'phone', 'web', 'cli')),
  platform text NOT NULL DEFAULT '' CHECK (platform IN ('', 'macos', 'windows', 'linux', 'ios', 'android', 'web')),
  first_seen_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, dpop_jkt)
);
CREATE INDEX IF NOT EXISTS account_sign_in_keys_seen ON account_sign_in_keys(last_seen_at);
ALTER TABLE account_sign_in_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_sign_in_keys FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_sign_in_keys_service ON account_sign_in_keys;
CREATE POLICY account_sign_in_keys_service ON account_sign_in_keys
  USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON account_sign_in_keys TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- new_sign_in and session_revoked carry the device's name and platform and when it happened in detail; never an
-- IP address.
ALTER TABLE email_outbox
  ADD COLUMN IF NOT EXISTS detail jsonb NOT NULL DEFAULT '{}'::jsonb,
  DROP CONSTRAINT IF EXISTS email_outbox_kind_check,
  ADD CONSTRAINT email_outbox_kind_check CHECK (kind IN ('setup', 'sign_in', 'closed', 'deletion_warning', 'invitation',
    'confirm_email', 'new_sign_in', 'session_revoked'));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_session_public_id(token_hash text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT
    SET search_path TO 'public', 'pg_temp'
AS $$
    SELECT 'ses_' || left(encode(sha256(convert_to('misty-session-id:' || token_hash, 'UTF8')), 'hex'), 32)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_session_ended() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'public', 'pg_temp'
AS $$
BEGIN
    PERFORM pg_notify('misty_space_control',
        '{"kind":"collab.session_ended","session_id":"' || misty_session_public_id(OLD.token_hash) || '"}');
    RETURN OLD;
END
$$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS sessions_ended ON sessions;
CREATE TRIGGER sessions_ended AFTER DELETE ON sessions FOR EACH ROW EXECUTE FUNCTION misty_session_ended();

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
    IF EXISTS (SELECT 1 FROM spaces s WHERE s.id = conversation.space_id AND s.require_second_factor)
       AND NOT EXISTS (SELECT 1 FROM account_second_factors f
                        WHERE f.user_id = candidate_user_id AND f.confirmed_at IS NOT NULL) THEN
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
-- Sessions stay signed out; the alerts' keys and their email are dropped.
SELECT set_config('app.rls_mode', 'service', true);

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

DROP TRIGGER IF EXISTS sessions_ended ON sessions;
DROP FUNCTION IF EXISTS misty_session_ended();
DROP FUNCTION IF EXISTS misty_session_public_id(text);
DELETE FROM email_outbox WHERE kind IN ('new_sign_in', 'session_revoked');
ALTER TABLE email_outbox
  DROP CONSTRAINT IF EXISTS email_outbox_kind_check,
  ADD CONSTRAINT email_outbox_kind_check CHECK (kind IN ('setup', 'sign_in', 'closed', 'deletion_warning', 'invitation',
    'confirm_email')),
  DROP COLUMN IF EXISTS detail;
DROP TABLE IF EXISTS account_sign_in_keys;
ALTER TABLE realtime_tickets DROP COLUMN IF EXISTS dpop_jkt;
ALTER TABLE device_sign_in_requests DROP COLUMN IF EXISTS dpop_jkt;
ALTER TABLE second_factor_challenges DROP COLUMN IF EXISTS dpop_jkt;
DELETE FROM sessions;
ALTER TABLE sessions
  DROP CONSTRAINT IF EXISTS sessions_host_parent,
  DROP COLUMN IF EXISTS parent_hash,
  DROP COLUMN IF EXISTS second_factor_at,
  DROP COLUMN IF EXISTS device_id,
  DROP COLUMN IF EXISTS app_version,
  DROP COLUMN IF EXISTS platform,
  DROP COLUMN IF EXISTS client,
  DROP COLUMN IF EXISTS dpop_jkt;
