-- +goose Up
SELECT set_config('app.rls_mode','service',true);
ALTER TABLE space_agent_requests ADD COLUMN notified_at timestamptz;

-- NOTIFY only carries the opaque ID. The short-lived encrypted frame stays
-- out of channel logs and can exceed Postgres' notification payload limit.
CREATE UNLOGGED TABLE agent_realtime_relay(
 id text PRIMARY KEY,
 origin text NOT NULL,
 destination text NOT NULL,
 thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
 actor_id text NOT NULL,
 connection_id text NOT NULL,
 message_id text NOT NULL,
 kind text NOT NULL CHECK(kind IN('stream','stop','steer','receipt')),
 body bytea NOT NULL CHECK(octet_length(body)<=131072),
 expires_at timestamptz NOT NULL DEFAULT now()+interval '15 seconds'
);
CREATE INDEX agent_realtime_expiry ON agent_realtime_relay(expires_at);
ALTER TABLE agent_realtime_relay ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_realtime_relay FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON agent_realtime_relay USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
  GRANT SELECT,INSERT,UPDATE,DELETE ON agent_realtime_relay TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE agent_realtime_relay;
ALTER TABLE space_agent_requests DROP COLUMN notified_at;
