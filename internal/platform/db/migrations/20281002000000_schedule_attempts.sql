-- +goose Up
-- Keep only the dispatch metadata needed to navigate to an existing run.
-- Prompts, replies, device details and raw dispatch errors stay out of this log.
CREATE TABLE space_schedule_attempts (
    id text PRIMARY KEY,
    schedule_id text NOT NULL REFERENCES space_schedules(id) ON DELETE CASCADE,
    channel_id text NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
    thread_id text REFERENCES space_agent_threads(id) ON DELETE SET NULL,
    automatic boolean NOT NULL,
    queued boolean NOT NULL,
    attempted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (queued OR thread_id IS NULL)
);
CREATE INDEX space_schedule_attempts_recent ON space_schedule_attempts(schedule_id, channel_id, attempted_at DESC, id DESC);
CREATE INDEX space_schedule_attempts_thread ON space_schedule_attempts(thread_id) WHERE thread_id IS NOT NULL;
ALTER TABLE space_schedule_attempts ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_schedule_attempts FORCE ROW LEVEL SECURITY;
CREATE POLICY space_schedule_attempts_service ON space_schedule_attempts
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_schedule_attempts TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE space_schedule_attempts;
