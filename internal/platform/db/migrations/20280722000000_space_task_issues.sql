-- +goose Up
-- A project's tasks kept in step with its GitHub repository's issues, after Kaneo's issue sync. Misty holds no
-- GitHub key: whoever opens Projects has their own gh read the issues and make or change them, and their Misty
-- records here which issue each task stands for and what both sides last agreed on, so the next person's sync
-- knows which side changed. Comments copied across are remembered so none is copied twice.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_project_setups ADD COLUMN issue_sync boolean NOT NULL DEFAULT false;
ALTER TABLE space_project_setups ADD COLUMN issue_sync_since timestamptz;

CREATE TABLE space_task_issues (
    task_id text PRIMARY KEY REFERENCES space_tasks(id) ON DELETE CASCADE,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    repo text NOT NULL CHECK (char_length(repo) BETWEEN 3 AND 200),
    number integer NOT NULL CHECK (number >= 1),
    url text NOT NULL CHECK (char_length(url) BETWEEN 1 AND 500),
    synced_title text NOT NULL DEFAULT '' CHECK (char_length(synced_title) <= 300),
    synced_body_hash text NOT NULL DEFAULT '' CHECK (char_length(synced_body_hash) <= 128),
    synced_open boolean NOT NULL DEFAULT true,
    synced_labels text[] NOT NULL DEFAULT '{}',
    copied_issue_comments text[] NOT NULL DEFAULT '{}',
    copied_task_comments text[] NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, number)
);

ALTER TABLE space_task_issues ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_issues FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_issues_members ON space_task_issues
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_task_issues TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_task_issues;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS issue_sync_since;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS issue_sync;
