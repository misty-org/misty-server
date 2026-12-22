-- +goose Up
CREATE TABLE IF NOT EXISTS space_task_executions (
    id text PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    agent_id text NOT NULL DEFAULT '',
    agent_display_name text NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN (
        'queued', 'claimed', 'session_bound', 'invoked', 'running',
        'needs_you', 'pending_review', 'completed', 'failed', 'canceled'
    )),
    progress_summary text NOT NULL DEFAULT '',
    completion_policy text NOT NULL DEFAULT 'human_review' CHECK (
        completion_policy IN ('human_review', 'auto_complete')
    ),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS space_task_executions_task_idx
    ON space_task_executions (space_id, task_id, updated_at DESC);

ALTER TABLE space_task_executions ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_executions FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS space_task_executions_member ON space_task_executions;
CREATE POLICY space_task_executions_member ON space_task_executions
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service() OR misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_task_executions TO misty_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS space_task_executions;
