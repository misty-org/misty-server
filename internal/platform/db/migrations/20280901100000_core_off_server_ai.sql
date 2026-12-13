-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE IF EXISTS space_orchestrators
    DROP COLUMN IF EXISTS voice_provider,
    DROP COLUMN IF EXISTS voice_id,
    DROP COLUMN IF EXISTS stt_model,
    DROP COLUMN IF EXISTS llm_model,
    DROP COLUMN IF EXISTS active_voice_channel_id,
    DROP COLUMN IF EXISTS muted,
    DROP COLUMN IF EXISTS deafened;

ALTER TABLE IF EXISTS space_core_messages
    ADD COLUMN IF NOT EXISTS run_by_user_id text REFERENCES users(id) ON DELETE SET NULL;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE IF EXISTS space_core_messages
    DROP COLUMN IF EXISTS run_by_user_id;

ALTER TABLE IF EXISTS space_orchestrators
    ADD COLUMN IF NOT EXISTS voice_provider text NOT NULL DEFAULT 'elevenlabs',
    ADD COLUMN IF NOT EXISTS voice_id text NOT NULL DEFAULT 'EXAVITQu4vr4xnSDxMaL',
    ADD COLUMN IF NOT EXISTS stt_model text NOT NULL DEFAULT 'scribe_v2_realtime',
    ADD COLUMN IF NOT EXISTS llm_model text NOT NULL DEFAULT 'gpt-4o',
    ADD COLUMN IF NOT EXISTS active_voice_channel_id text,
    ADD COLUMN IF NOT EXISTS muted boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS deafened boolean NOT NULL DEFAULT false;
