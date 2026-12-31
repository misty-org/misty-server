-- +goose Up
CREATE TABLE IF NOT EXISTS user_notification_prefs (
  user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  default_level text NOT NULL DEFAULT 'mentions' CHECK (default_level IN ('all', 'mentions', 'off')),
  overrides_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  quiet_hours_enabled boolean NOT NULL DEFAULT false,
  quiet_hours_start text NOT NULL DEFAULT '22:00',
  quiet_hours_end text NOT NULL DEFAULT '08:00',
  quiet_hours_tz text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE user_notification_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_notification_prefs FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS user_notification_prefs_owner ON user_notification_prefs;
CREATE POLICY user_notification_prefs_owner ON user_notification_prefs
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service() OR user_id = misty_rls_user_id());

ALTER TABLE space_messages
  ADD COLUMN IF NOT EXISTS silent boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS reply_notify boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE space_messages
  DROP COLUMN IF EXISTS reply_notify,
  DROP COLUMN IF EXISTS silent;
DROP TABLE IF EXISTS user_notification_prefs;
