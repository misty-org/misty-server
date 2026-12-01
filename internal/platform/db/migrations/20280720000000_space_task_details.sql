-- +goose Up
-- What a task carries beyond its first fields, after Kaneo's: a start date beside the due date, links between
-- tasks (one blocks another, or two are related), links out to anything on the web, and files attached to it.
-- A task's files are the Space's own message attachments, held by the task instead of a message; one taken off
-- a task is unsent again and goes the way of any unsent attachment.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_tasks ADD COLUMN start_on date;
ALTER TABLE space_tasks ADD CONSTRAINT space_tasks_dates_check CHECK (start_on IS NULL OR due_on IS NULL OR start_on <= due_on);

CREATE TABLE space_task_relations (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    source_task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    target_task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('blocks', 'related')),
    created_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_by_agent_id text NOT NULL DEFAULT '' CHECK (char_length(created_by_agent_id) <= 200),
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (source_task_id <> target_task_id)
);
CREATE UNIQUE INDEX space_task_relations_pair ON space_task_relations(LEAST(source_task_id, target_task_id), GREATEST(source_task_id, target_task_id));
CREATE INDEX space_task_relations_target ON space_task_relations(target_task_id);
CREATE INDEX space_task_relations_creator ON space_task_relations(created_by_user_id) WHERE created_by_user_id IS NOT NULL;

CREATE TABLE space_task_links (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    url text NOT NULL CHECK (char_length(url) BETWEEN 1 AND 2000),
    title text NOT NULL DEFAULT '' CHECK (char_length(title) <= 200),
    created_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_by_agent_id text NOT NULL DEFAULT '' CHECK (char_length(created_by_agent_id) <= 200),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_task_links_task ON space_task_links(task_id, created_at);
CREATE INDEX space_task_links_creator ON space_task_links(created_by_user_id) WHERE created_by_user_id IS NOT NULL;

ALTER TABLE space_message_attachments ADD COLUMN task_id text REFERENCES space_tasks(id) ON DELETE SET NULL;
CREATE INDEX space_message_attachments_task ON space_message_attachments(task_id, created_at) WHERE task_id IS NOT NULL;

ALTER TABLE space_task_relations ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_relations FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_relations_members ON space_task_relations
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_links FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_links_members ON space_task_links
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_task_relations, space_task_links TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP INDEX IF EXISTS space_message_attachments_task;
ALTER TABLE space_message_attachments DROP COLUMN IF EXISTS task_id;
DROP TABLE IF EXISTS space_task_links;
DROP TABLE IF EXISTS space_task_relations;
ALTER TABLE space_tasks DROP CONSTRAINT IF EXISTS space_tasks_dates_check;
ALTER TABLE space_tasks DROP COLUMN IF EXISTS start_on;
