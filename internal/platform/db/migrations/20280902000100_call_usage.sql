-- +goose Up
-- Seconds in calls, per account and usage period. call_seconds caps them (NULL is unlimited) and call_video_height
-- caps the video a person publishes, which the call token's answer passes to the app. Each LiveKit participant is one
-- row, opened by LiveKit's participant_joined webhook and closed by participant_left, room_finished or the minute
-- sweep of LiveKit's rooms; an open row counts up to now.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_controls
  ADD COLUMN IF NOT EXISTS call_seconds bigint CHECK (call_seconds IS NULL OR call_seconds >= 0),
  ADD COLUMN IF NOT EXISTS call_video_height bigint CHECK (call_video_height IS NULL OR call_video_height > 0);

CREATE TABLE IF NOT EXISTS account_call_sessions (
  room text NOT NULL CHECK (char_length(room) BETWEEN 1 AND 512),
  participant_sid text NOT NULL CHECK (char_length(participant_sid) BETWEEN 1 AND 128),
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  joined_at timestamptz NOT NULL,
  left_at timestamptz,
  PRIMARY KEY (room, participant_sid),
  CONSTRAINT account_call_sessions_order CHECK (left_at IS NULL OR left_at >= joined_at)
);
CREATE INDEX IF NOT EXISTS account_call_sessions_user_idx ON account_call_sessions(user_id, joined_at);
CREATE INDEX IF NOT EXISTS account_call_sessions_open_idx ON account_call_sessions(room) WHERE left_at IS NULL;
CREATE INDEX IF NOT EXISTS account_call_sessions_left_idx ON account_call_sessions(left_at) WHERE left_at IS NOT NULL;

ALTER TABLE account_call_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_call_sessions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_call_sessions_access ON account_call_sessions;
CREATE POLICY account_call_sessions_access ON account_call_sessions
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON account_call_sessions TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS account_call_sessions;
ALTER TABLE account_controls
  DROP COLUMN IF EXISTS call_video_height,
  DROP COLUMN IF EXISTS call_seconds;
