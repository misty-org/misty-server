-- +goose Up
-- A project's task templates: a named starting point for a new task, with its title, description, priority, labels
-- and field values filled in, kept with the project's setup and changed by its admins.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_task_templates (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    title text NOT NULL DEFAULT '' CHECK (char_length(title) <= 240),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 20000),
    priority text NOT NULL DEFAULT 'none' CHECK (priority IN ('none', 'low', 'medium', 'high', 'urgent')),
    label_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
    field_values jsonb NOT NULL DEFAULT '{}'::jsonb,
    position integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_task_templates_project ON space_task_templates(project_id, position);

ALTER TABLE space_task_templates ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_templates FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_templates_members ON space_task_templates
    USING (misty_rls_is_service() OR misty_is_space_member(space_id)) WITH CHECK (misty_rls_is_service());
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_task_templates TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_task_templates;
