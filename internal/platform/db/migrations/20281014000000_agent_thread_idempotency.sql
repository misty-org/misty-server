-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE agent_thread_creation_requests (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    space_id TEXT NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL CHECK (char_length(idempotency_key) BETWEEN 1 AND 200),
    request_fingerprint TEXT NOT NULL,
    thread_id TEXT NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, space_id, channel_id, idempotency_key)
);
ALTER TABLE agent_thread_creation_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_thread_creation_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_thread_creation_requests_service ON agent_thread_creation_requests
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON agent_thread_creation_requests TO misty_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS agent_thread_creation_requests;
