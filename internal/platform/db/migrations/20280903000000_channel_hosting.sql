-- +goose Up
-- Channel hosting and device readiness (Phase 1 of Core: the Space orchestrator).
-- Each realtime connection reports which engines are installed and signed in on its device (ready_engines).
-- Readiness lives on device_presence and disappears automatically when the connection closes.
-- A member may turn on Take runs for an agent channel on their computer (space_channel_hosts),
-- and a channel may name one default device among those with Take runs on.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE device_presence
  ADD COLUMN IF NOT EXISTS ready_engines text[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS space_channel_hosts (
  conversation_id text NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  take_runs boolean NOT NULL DEFAULT false,
  hosting_mode text NOT NULL DEFAULT 'supervised' CHECK (hosting_mode IN ('accept_edits', 'supervised')),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (conversation_id, user_id, device_id),
  FOREIGN KEY (user_id, device_id) REFERENCES account_devices(user_id, device_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS space_channel_hosts_space ON space_channel_hosts(space_id, conversation_id);
CREATE INDEX IF NOT EXISTS space_channel_hosts_device ON space_channel_hosts(user_id, device_id) WHERE take_runs;

ALTER TABLE space_channel_hosts ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_channel_hosts FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS space_channel_hosts_service ON space_channel_hosts;
CREATE POLICY space_channel_hosts_service ON space_channel_hosts
  USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE space_conversations
  ADD COLUMN IF NOT EXISTS default_device_id text,
  ADD COLUMN IF NOT EXISTS default_device_user_id text REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_default_device;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_default_device CHECK (
  (default_device_id IS NULL AND default_device_user_id IS NULL)
  OR (default_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
      AND default_device_user_id IS NOT NULL));

ALTER TABLE space_agent_queue
  ADD COLUMN IF NOT EXISTS target_user_id text REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE space_agent_queue DROP CONSTRAINT IF EXISTS space_agent_queue_target;
ALTER TABLE space_agent_queue ADD CONSTRAINT space_agent_queue_target CHECK (
  (target_device_id IS NULL OR target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')
  AND (target_user_id IS NULL OR target_device_id IS NOT NULL)
  AND (target_refused IS NULL OR (target_device_id IS NOT NULL AND target_refused IN ('remote_control_off', 'hosting_off'))));
CREATE INDEX IF NOT EXISTS space_agent_queue_target_owner ON space_agent_queue(COALESCE(target_user_id, sender_user_id), target_device_id)
  WHERE target_device_id IS NOT NULL;

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_channel_hosts TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP INDEX IF EXISTS space_agent_queue_target_owner;
ALTER TABLE space_agent_queue DROP CONSTRAINT IF EXISTS space_agent_queue_target;
ALTER TABLE space_agent_queue DROP COLUMN IF EXISTS target_user_id;
ALTER TABLE space_agent_queue ADD CONSTRAINT space_agent_queue_target CHECK (
  (target_device_id IS NULL OR target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')
  AND (target_refused IS NULL OR (target_device_id IS NOT NULL AND target_refused IN ('remote_control_off'))));

ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_default_device;
ALTER TABLE space_conversations
  DROP COLUMN IF EXISTS default_device_user_id,
  DROP COLUMN IF EXISTS default_device_id;

DROP TABLE IF EXISTS space_channel_hosts;
ALTER TABLE device_presence DROP COLUMN IF EXISTS ready_engines;
