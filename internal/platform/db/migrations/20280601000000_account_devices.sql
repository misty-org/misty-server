-- +goose Up
-- The person's computers signed in to this account, so each can reach the others' files peer to peer.
-- Computers on one account trust each other through the account: nothing is paired or approved.
-- endpoint_id is the computer's iroh endpoint id, its Ed25519 public key in hex. Where a computer can
-- be reached is never stored here: the server keeps it only while that computer's realtime connection
-- is open. session_id is the public id of the session that last said hello from it, so removing the
-- computer signs it out rather than letting it register again on its next connection. This is not the
-- old trusted_devices, which a trim dropped with its policies and keys.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE account_devices (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
  platform text NOT NULL CHECK (platform IN ('macos', 'windows', 'linux')),
  endpoint_id text NOT NULL CHECK (endpoint_id ~ '^[0-9a-f]{64}$'),
  session_id text NOT NULL DEFAULT '' CHECK (char_length(session_id) <= 128),
  created_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, device_id),
  CONSTRAINT account_devices_user_endpoint_key UNIQUE (user_id, endpoint_id)
);
CREATE INDEX account_devices_endpoint_idx ON account_devices (endpoint_id);

ALTER TABLE account_devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_devices FORCE ROW LEVEL SECURITY;
CREATE POLICY account_devices_owner ON account_devices
  USING (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id())
  WITH CHECK (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON account_devices TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS account_devices;
