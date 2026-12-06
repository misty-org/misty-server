-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE space_agents DROP COLUMN IF EXISTS voice_id;
DROP TABLE IF EXISTS voice_transcripts;
DROP TABLE IF EXISTS voice_live_sessions;

-- +goose Down
SELECT 1;
