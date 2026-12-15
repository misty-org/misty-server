-- +goose Up
-- The hidden run has exactly one existing, human-authored text anchor. Keep
-- this binding if a source is deleted so access revalidation fails closed.
CREATE TABLE space_agent_mentions (
    thread_id text PRIMARY KEY REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    source_message_id text NOT NULL,
    agent_id text NOT NULL,
    actor_id text NOT NULL,
    client_nonce text NOT NULL,
    selected_ids text[] NOT NULL CHECK (cardinality(selected_ids)<=8),
    source_digest text NOT NULL,
    expires_at timestamptz NOT NULL DEFAULT now()+interval '30 minutes',
    UNIQUE(source_message_id,agent_id),
    UNIQUE(actor_id,client_nonce)
);
ALTER TABLE space_agent_mentions ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_agent_mentions FORCE ROW LEVEL SECURITY;
CREATE POLICY service_only ON space_agent_mentions USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
    GRANT SELECT,INSERT,UPDATE,DELETE ON space_agent_mentions TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
