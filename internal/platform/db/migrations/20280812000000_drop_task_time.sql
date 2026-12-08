-- +goose Up
-- Time tracking is gone: tasks keep no timers or logged time.
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_task_time_entries;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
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
ALTER TABLE space_task_time_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_time_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_time_entries_members ON space_task_time_entries
    USING (misty_rls_is_service() OR misty_is_space_member(space_id)) WITH CHECK (misty_rls_is_service());
