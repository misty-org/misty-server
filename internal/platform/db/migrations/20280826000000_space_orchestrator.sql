-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations
    ADD COLUMN IF NOT EXISTS is_orchestrator boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS archived_at timestamptz;

CREATE UNIQUE INDEX IF NOT EXISTS space_conversations_one_orchestrator
    ON space_conversations(space_id) WHERE is_orchestrator;

CREATE TABLE IF NOT EXISTS space_orchestrators (
    space_id text PRIMARY KEY REFERENCES spaces(id) ON DELETE CASCADE,
    conversation_id text NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
    agent_id text NOT NULL,
    name text NOT NULL DEFAULT 'Orchestrator',
    instructions text NOT NULL DEFAULT '',
    voice_provider text NOT NULL DEFAULT 'elevenlabs',
    voice_id text NOT NULL DEFAULT 'EXAVITQu4vr4xnSDxMaL',
    stt_model text NOT NULL DEFAULT 'scribe_v2_realtime',
    llm_model text NOT NULL DEFAULT 'gpt-4o',
    active_voice_channel_id text,
    muted boolean NOT NULL DEFAULT false,
    deafened boolean NOT NULL DEFAULT false,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose StatementBegin
DO $$
BEGIN
    ALTER TABLE space_orchestrators ENABLE ROW LEVEL SECURITY;
    ALTER TABLE space_orchestrators FORCE ROW LEVEL SECURITY;
    DROP POLICY IF EXISTS space_orchestrators_service ON space_orchestrators;
    CREATE POLICY space_orchestrators_service ON space_orchestrators
        USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_orchestrators TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS space_orchestrators;
DROP INDEX IF EXISTS space_conversations_one_orchestrator;
ALTER TABLE space_conversations
    DROP COLUMN IF EXISTS archived_at,
    DROP COLUMN IF EXISTS is_orchestrator;
