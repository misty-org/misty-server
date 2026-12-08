-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_agent_thread_chunks (
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    hash text NOT NULL CHECK (hash ~ '^[0-9a-f]{64}$'),
    space_id text NOT NULL,
    object_key text NOT NULL UNIQUE,
    byte_size bigint NOT NULL CHECK (byte_size BETWEEN 12 AND 2097152),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    uploaded_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, hash)
);
CREATE INDEX space_agent_thread_chunks_uploader ON space_agent_thread_chunks(thread_id, uploaded_by);
CREATE INDEX space_agent_thread_chunks_space ON space_agent_thread_chunks(space_id);

CREATE TABLE space_agent_thread_manifests (
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    version bigint NOT NULL CHECK (version >= 1),
    space_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 12 AND 4194304),
    turn_nonce text NOT NULL CHECK (char_length(turn_nonce) BETWEEN 1 AND 128),
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, version)
);
CREATE INDEX space_agent_thread_manifests_creator ON space_agent_thread_manifests(thread_id, created_by);

-- +goose StatementBegin
DO $$
DECLARE
    item text;
BEGIN
    FOREACH item IN ARRAY ARRAY['space_agent_thread_chunks', 'space_agent_thread_manifests'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', item);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', item);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())',
            item || '_service', item);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', item);
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_agent_thread_manifests;
DROP TABLE IF EXISTS space_agent_thread_chunks;
