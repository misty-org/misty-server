-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_orchestrators
  ADD COLUMN IF NOT EXISTS voice_key_sealed bytea,
  ADD COLUMN IF NOT EXISTS voice_turns_per_day integer NOT NULL DEFAULT 50 CHECK (voice_turns_per_day BETWEEN 0 AND 1000);

CREATE TABLE IF NOT EXISTS space_voice_usage (
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  day date NOT NULL,
  kind text NOT NULL CHECK (kind IN ('realtime_scribe', 'tts_websocket')),
  uses integer NOT NULL DEFAULT 0,
  PRIMARY KEY (space_id, user_id, day, kind)
);

ALTER TABLE space_voice_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_voice_usage FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS space_voice_usage_service ON space_voice_usage;
CREATE POLICY space_voice_usage_service ON space_voice_usage
  USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_voice_usage TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS space_voice_usage;
ALTER TABLE space_orchestrators
  DROP COLUMN IF EXISTS voice_turns_per_day,
  DROP COLUMN IF EXISTS voice_key_sealed;
