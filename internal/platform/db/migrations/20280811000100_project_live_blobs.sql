-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE project_live_blobs (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main'),
    name text NOT NULL CHECK (name ~ '^e[0-9]{1,20}\.[0-9a-f]{64}$'),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    byte_size bigint NOT NULL CHECK (byte_size BETWEEN 1 AND 53477376),
    object_key text NOT NULL,
    user_id text NOT NULL,
    device_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, branch, name)
);

ALTER TABLE project_live_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_live_blobs FORCE ROW LEVEL SECURITY;
CREATE POLICY project_live_blobs_service ON project_live_blobs USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_live_blobs TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_live_blobs;
