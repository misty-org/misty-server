-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE project_chat_snapshots (
    id text PRIMARY KEY CHECK (id ~ '^[0-9a-f]{32}$'),
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    author_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    head bytea NOT NULL CHECK (octet_length(head) BETWEEN 1 AND 8192),
    body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 1048576),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX project_chat_snapshots_project ON project_chat_snapshots(project_id, created_at DESC);
CREATE INDEX project_chat_snapshots_author ON project_chat_snapshots(author_user_id);

ALTER TABLE project_chat_snapshots ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_chat_snapshots FORCE ROW LEVEL SECURITY;
CREATE POLICY project_chat_snapshots_service ON project_chat_snapshots
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_chat_snapshots TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_chat_snapshots;
