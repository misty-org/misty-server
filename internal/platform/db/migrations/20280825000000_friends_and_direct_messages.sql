-- +goose Up
-- Restore standalone Direct Messages (spaces.kind = 'direct'), Friends, Friend Privacy, and DM call keys.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE spaces
  ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'space',
  ADD COLUMN IF NOT EXISTS direct_key text;

ALTER TABLE spaces DROP CONSTRAINT IF EXISTS spaces_kind_check;
ALTER TABLE spaces ADD CONSTRAINT spaces_kind_check CHECK (kind IN ('space', 'direct'));

CREATE UNIQUE INDEX IF NOT EXISTS spaces_direct_key_idx ON spaces (direct_key)
  WHERE direct_key IS NOT NULL AND lifecycle_state = 'active';

CREATE TABLE IF NOT EXISTS friendships (
  user_low text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  user_high text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  state text NOT NULL CHECK (state IN ('pending', 'accepted')),
  requested_by text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  accepted_at timestamptz,
  PRIMARY KEY (user_low, user_high),
  CHECK (user_low < user_high),
  CHECK (requested_by IN (user_low, user_high))
);
CREATE INDEX IF NOT EXISTS friendships_high_idx ON friendships (user_high);
CREATE INDEX IF NOT EXISTS friendships_requester_idx ON friendships (requested_by, created_at);

CREATE TABLE IF NOT EXISTS friend_request_sends (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  sent_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS friend_request_sends_idx ON friend_request_sends (user_id, sent_at);

CREATE TABLE IF NOT EXISTS user_privacy (
  user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  friend_requests text NOT NULL DEFAULT 'everyone' CHECK (friend_requests IN ('everyone', 'shared_spaces')),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS call_keys (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  key_id text NOT NULL CHECK (char_length(key_id) BETWEEN 8 AND 64),
  public_key text NOT NULL CHECK (char_length(public_key) BETWEEN 32 AND 256),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, key_id)
);

ALTER TABLE account_controls
  ADD COLUMN IF NOT EXISTS friend_requests_per_day bigint CHECK (friend_requests_per_day IS NULL OR friend_requests_per_day >= 0);

ALTER TABLE friendships ENABLE ROW LEVEL SECURITY;
ALTER TABLE friendships FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS friendships_policy ON friendships;
CREATE POLICY friendships_policy ON friendships
  USING (public.misty_rls_is_service() OR public.misty_rls_user_id() IN (user_low, user_high))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_rls_user_id() IN (user_low, user_high));

ALTER TABLE friend_request_sends ENABLE ROW LEVEL SECURITY;
ALTER TABLE friend_request_sends FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS friend_request_sends_policy ON friend_request_sends;
CREATE POLICY friend_request_sends_policy ON friend_request_sends
  USING (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id())
  WITH CHECK (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id());

ALTER TABLE user_privacy ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_privacy FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS user_privacy_policy ON user_privacy;
CREATE POLICY user_privacy_policy ON user_privacy
  USING (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id())
  WITH CHECK (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id());

ALTER TABLE call_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE call_keys FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS call_keys_policy ON call_keys;
CREATE POLICY call_keys_policy ON call_keys
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON friendships, friend_request_sends, user_privacy, call_keys TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS call_keys;
DROP TABLE IF EXISTS user_privacy;
DROP TABLE IF EXISTS friend_request_sends;
DROP TABLE IF EXISTS friendships;
ALTER TABLE account_controls DROP COLUMN IF EXISTS friend_requests_per_day;
DROP INDEX IF EXISTS spaces_direct_key_idx;
ALTER TABLE spaces DROP CONSTRAINT IF EXISTS spaces_kind_check;
ALTER TABLE spaces DROP COLUMN IF EXISTS direct_key, DROP COLUMN IF EXISTS kind;
