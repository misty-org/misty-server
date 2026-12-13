-- +goose Up
-- Remote control (plans/agents-t3-code-herdr.md, step 7). A computer is the device its session was bound to at
-- sign-in, never what a connection says; the iroh endpoint id that once named a computer goes. Each computer's host
-- reports whether it allows control from the person's other devices (remote_control, advisory: the computer checks
-- again), and one computer per account may be the main one. device_presence says which server holds which realtime
-- connection of which device, so a request reaches a computer's host whichever server it arrived on; a server's rows
-- go when its connections close, and a stopped server's rows are cleared by the next server to start. The server
-- relays requests and answers and keeps none of them. A queued message may name one of its sender's computers to run
-- on (target_device_id): it waits in the queue until that computer is there to start it, and says when the computer
-- refused it because its control is off.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_devices DROP CONSTRAINT IF EXISTS account_devices_user_endpoint_key;
DROP INDEX IF EXISTS account_devices_endpoint_idx;
ALTER TABLE account_devices
  DROP COLUMN IF EXISTS endpoint_id,
  ADD COLUMN IF NOT EXISTS remote_control boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS is_main boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX IF NOT EXISTS account_devices_one_main ON account_devices(user_id) WHERE is_main;

ALTER TABLE space_agent_queue
  ADD COLUMN IF NOT EXISTS target_device_id text,
  ADD COLUMN IF NOT EXISTS target_refused text;
ALTER TABLE space_agent_queue DROP CONSTRAINT IF EXISTS space_agent_queue_target;
ALTER TABLE space_agent_queue ADD CONSTRAINT space_agent_queue_target CHECK (
  (target_device_id IS NULL OR target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$')
  AND (target_refused IS NULL OR (target_device_id IS NOT NULL AND target_refused IN ('remote_control_off'))));
CREATE INDEX IF NOT EXISTS space_agent_queue_target ON space_agent_queue(sender_user_id, target_device_id)
  WHERE target_device_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS device_presence (
  connection_id text PRIMARY KEY CHECK (char_length(connection_id) BETWEEN 1 AND 128),
  instance_id text NOT NULL CHECK (char_length(instance_id) BETWEEN 1 AND 64),
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  role text NOT NULL CHECK (role IN ('host', 'app')),
  connected_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS device_presence_device ON device_presence(user_id, device_id, role);
CREATE INDEX IF NOT EXISTS device_presence_instance ON device_presence(instance_id);
ALTER TABLE device_presence ENABLE ROW LEVEL SECURITY;
ALTER TABLE device_presence FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS device_presence_service ON device_presence;
CREATE POLICY device_presence_service ON device_presence
  USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
DROP POLICY IF EXISTS device_presence_owner ON device_presence;
CREATE POLICY device_presence_owner ON device_presence FOR SELECT
  USING (user_id = public.misty_rls_user_id());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON device_presence TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Computers register again on their next hello, since an endpoint id can't be brought back.
SELECT set_config('app.rls_mode', 'service', true);

DROP INDEX IF EXISTS space_agent_queue_target;
ALTER TABLE space_agent_queue DROP CONSTRAINT IF EXISTS space_agent_queue_target;
ALTER TABLE space_agent_queue DROP COLUMN IF EXISTS target_refused, DROP COLUMN IF EXISTS target_device_id;
DROP TABLE IF EXISTS device_presence;
DROP INDEX IF EXISTS account_devices_one_main;
DELETE FROM account_devices;
ALTER TABLE account_devices
  DROP COLUMN IF EXISTS is_main,
  DROP COLUMN IF EXISTS remote_control,
  ADD COLUMN IF NOT EXISTS endpoint_id text NOT NULL CHECK (endpoint_id ~ '^[0-9a-f]{64}$');
ALTER TABLE account_devices ADD CONSTRAINT account_devices_user_endpoint_key UNIQUE (user_id, endpoint_id);
CREATE INDEX IF NOT EXISTS account_devices_endpoint_idx ON account_devices (endpoint_id);
