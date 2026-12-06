-- +goose Up
-- Live branches (misty/docs/plans/projects-redesign.md, step 5). Every branch's working state is a Yjs document its
-- owner's devices edit; each edit goes out as an update sealed with the Project's live key, so the server stores and
-- relays bytes it can't read and sees no file paths. Only the branch's owner writes its log, under the current key
-- epoch; every member reads it. A snapshot sealed by the owner replaces the updates it covers, so a branch stays
-- whole and committable while its person is away. Presence lines (who works on what) are sealed the same way and
-- kept only as each device's latest.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE project_live_updates (
    id bigserial PRIMARY KEY,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 262144),
    user_id text NOT NULL,
    device_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX project_live_updates_branch ON project_live_updates(project_id, branch, id);

CREATE TABLE project_live_snapshots (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200),
    covers_id bigint NOT NULL CHECK (covers_id >= 0),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 67108864),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, branch)
);

CREATE TABLE project_live_presence (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 8192),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id, device_id)
);

-- +goose StatementBegin
DO $$
DECLARE name text;
BEGIN
    FOREACH name IN ARRAY ARRAY['project_live_updates', 'project_live_snapshots', 'project_live_presence'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', name);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', name);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())', name || '_service', name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', name);
        END IF;
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT USAGE ON SEQUENCE project_live_updates_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_live_presence, project_live_snapshots, project_live_updates;
