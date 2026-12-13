-- +goose Up
-- Push to the phone, bound to the session that registered it. A phone session (client 'phone', platform ios or
-- android) holds its push targets: its APNs device token, its push-to-start token, one Live Activity token per
-- thread, or its Web Push endpoint with its keys. Each target's secret is sealed at rest, bound to its table,
-- column and row. A session's delivery filter (its Spaces setting and muted list) is that phone's own and never
-- reaches another device. push_outbox holds what waits to be sent and nothing once it is sent: a sent row is
-- deleted, a newer row with the same collapse key replaces one not yet sent, and everything goes with its target
-- and its session (ON DELETE CASCADE), so signing out, a revoked session or a reused refresh token leaves nothing
-- behind. waiting_since records when a running turn began waiting on its sender.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE IF NOT EXISTS session_push_targets (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 64),
  session_hash text NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN ('apns', 'apns_start', 'apns_activity', 'webpush')),
  environment text NOT NULL DEFAULT '' CHECK (environment IN ('', 'sandbox', 'production')),
  thread_id text NOT NULL DEFAULT '' CHECK (char_length(thread_id) <= 128),
  secret bytea NOT NULL CHECK (octet_length(secret) BETWEEN 1 AND 4096),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (session_hash, kind, thread_id),
  CONSTRAINT session_push_targets_thread CHECK ((kind = 'apns_activity') = (thread_id <> '')),
  CONSTRAINT session_push_targets_environment CHECK ((kind = 'webpush') = (environment = ''))
);
CREATE INDEX IF NOT EXISTS session_push_targets_user ON session_push_targets(user_id, kind);

CREATE TABLE IF NOT EXISTS session_push_filters (
  session_hash text PRIMARY KEY REFERENCES sessions(token_hash) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  spaces text NOT NULL DEFAULT 'mentions' CHECK (spaces IN ('mentions', 'all', 'off')),
  muted text[] NOT NULL DEFAULT '{}' CHECK (cardinality(muted) <= 500),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS push_outbox (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  target_id text NOT NULL REFERENCES session_push_targets(id) ON DELETE CASCADE,
  code text NOT NULL CHECK (char_length(code) BETWEEN 1 AND 64),
  collapse text NOT NULL CHECK (char_length(collapse) BETWEEN 1 AND 128),
  body jsonb NOT NULL CHECK (octet_length(body::text) <= 4096),
  send_after timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  lease_until timestamptz
);
CREATE INDEX IF NOT EXISTS push_outbox_due ON push_outbox(send_after);
CREATE INDEX IF NOT EXISTS push_outbox_target ON push_outbox(target_id, collapse);

DROP TRIGGER IF EXISTS push_outbox_insert_notify ON push_outbox;
CREATE TRIGGER push_outbox_insert_notify AFTER INSERT ON push_outbox
FOR EACH ROW EXECUTE FUNCTION misty_notify_worker_queue('push');
DROP TRIGGER IF EXISTS push_outbox_update_notify ON push_outbox;
CREATE TRIGGER push_outbox_update_notify AFTER UPDATE OF send_after ON push_outbox
FOR EACH ROW WHEN (OLD.send_after IS DISTINCT FROM NEW.send_after)
EXECUTE FUNCTION misty_notify_worker_queue('push');

ALTER TABLE space_agent_leases ADD COLUMN IF NOT EXISTS waiting_since timestamptz;

ALTER TABLE session_push_targets ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_push_targets FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS session_push_targets_service ON session_push_targets;
CREATE POLICY session_push_targets_service ON session_push_targets
  USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

ALTER TABLE session_push_filters ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_push_filters FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS session_push_filters_service ON session_push_filters;
CREATE POLICY session_push_filters_service ON session_push_filters
  USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

ALTER TABLE push_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_outbox FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS push_outbox_service ON push_outbox;
CREATE POLICY push_outbox_service ON push_outbox
  USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON session_push_targets, session_push_filters, push_outbox TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agent_leases DROP COLUMN IF EXISTS waiting_since;
DROP TABLE IF EXISTS push_outbox;
DROP TABLE IF EXISTS session_push_filters;
DROP TABLE IF EXISTS session_push_targets;
