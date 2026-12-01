-- +goose Up
-- How a project works, after Kaneo's: its icon and whether subtasks show among its tasks; its own columns,
-- each standing for one of the task states (todo, in progress, in review, done), so a task in "QA" is in review;
-- its own fields with a value per task; rules that move a task when its pull request opens or merges; a task that
-- repeats once it is done; and the time people spend on a task. A task with no column sits in the first column
-- of its state.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_project_setups (
    project_id text PRIMARY KEY REFERENCES space_projects(id) ON DELETE CASCADE,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    icon text NOT NULL DEFAULT '' CHECK (char_length(icon) <= 40),
    include_subtasks boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE space_project_columns (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    kind text NOT NULL CHECK (kind IN ('todo', 'in_progress', 'in_review', 'done')),
    position integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_project_columns_project ON space_project_columns(project_id, position);

ALTER TABLE space_tasks ADD COLUMN column_id text REFERENCES space_project_columns(id) ON DELETE SET NULL;
ALTER TABLE space_tasks ADD COLUMN recurrence jsonb;
CREATE INDEX space_tasks_column ON space_tasks(column_id) WHERE column_id IS NOT NULL;

CREATE TABLE space_project_fields (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    kind text NOT NULL CHECK (kind IN ('text', 'number', 'date', 'select', 'multiselect', 'checkbox')),
    options jsonb NOT NULL DEFAULT '[]'::jsonb,
    hidden_options jsonb NOT NULL DEFAULT '[]'::jsonb,
    required boolean NOT NULL DEFAULT false,
    default_value text NOT NULL DEFAULT '' CHECK (char_length(default_value) <= 2000),
    position integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_project_fields_project ON space_project_fields(project_id, position);

CREATE TABLE space_task_field_values (
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    field_id text NOT NULL REFERENCES space_project_fields(id) ON DELETE CASCADE,
    value text NOT NULL CHECK (char_length(value) BETWEEN 1 AND 2000),
    PRIMARY KEY (task_id, field_id)
);
CREATE INDEX space_task_field_values_field ON space_task_field_values(field_id);

CREATE TABLE space_project_rules (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    event text NOT NULL CHECK (event IN ('pr_opened', 'pr_merged')),
    column_id text NOT NULL REFERENCES space_project_columns(id) ON DELETE CASCADE,
    UNIQUE (project_id, event)
);

CREATE TABLE space_task_time_entries (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    user_id text REFERENCES users(id) ON DELETE SET NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    note text NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE INDEX space_task_time_entries_task ON space_task_time_entries(task_id, started_at);
CREATE INDEX space_task_time_entries_user ON space_task_time_entries(user_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX space_task_time_entries_running ON space_task_time_entries(task_id, user_id) WHERE ended_at IS NULL;

-- +goose StatementBegin
DO $$
DECLARE name text;
BEGIN
    FOREACH name IN ARRAY ARRAY['space_project_setups', 'space_project_columns', 'space_project_fields',
        'space_task_field_values', 'space_project_rules', 'space_task_time_entries'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', name);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', name);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service() OR misty_is_space_member(space_id)) WITH CHECK (misty_rls_is_service())',
            name || '_members', name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', name);
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_task_time_entries;
DROP TABLE IF EXISTS space_project_rules;
DROP TABLE IF EXISTS space_task_field_values;
DROP TABLE IF EXISTS space_project_fields;
DROP INDEX IF EXISTS space_tasks_column;
ALTER TABLE space_tasks DROP COLUMN IF EXISTS recurrence;
ALTER TABLE space_tasks DROP COLUMN IF EXISTS column_id;
DROP TABLE IF EXISTS space_project_columns;
DROP TABLE IF EXISTS space_project_setups;
