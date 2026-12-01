-- +goose Up
-- Who may see a project, after Kaneo's project access: everyone in the Space, as before, or only the members
-- picked for it. The Space's owner and whoever holds tasks.manage always see every project. A project kept to
-- picked members hides its tasks, comments, activity and events from everyone else in the Space. A pick counts
-- only while its person stays in the Space: one who leaves and comes back is no longer picked.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_project_setups ADD COLUMN access text NOT NULL DEFAULT 'everyone' CHECK (access IN ('everyone', 'picked'));

CREATE TABLE space_project_members (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id)
);
CREATE INDEX space_project_members_user ON space_project_members(user_id, space_id);

ALTER TABLE space_project_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_project_members FORCE ROW LEVEL SECURITY;
CREATE POLICY space_project_members_members ON space_project_members
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_project_members TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_project_members;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS access;
