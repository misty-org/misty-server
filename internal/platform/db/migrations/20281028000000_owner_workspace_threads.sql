-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE IF NOT EXISTS owner_workspace_threads (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  workspace_id text NOT NULL REFERENCES owner_workspaces(id) ON DELETE CASCADE,
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 256),
  git_branch text,
  worktree_path text,
  is_default boolean NOT NULL DEFAULT false,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  archived_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- Enforce unique active thread name per workspace (case-insensitive).
CREATE UNIQUE INDEX IF NOT EXISTS owner_workspace_threads_unique_name_idx
  ON owner_workspace_threads (workspace_id, lower(name))
  WHERE archived_at IS NULL;

CREATE INDEX IF NOT EXISTS owner_workspace_threads_owner_ws_idx
  ON owner_workspace_threads (owner_user_id, server_id, workspace_id, updated_at DESC);

ALTER TABLE owner_workspace_threads ENABLE ROW LEVEL SECURITY;
ALTER TABLE owner_workspace_threads FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS owner_workspace_threads_service ON owner_workspace_threads;
CREATE POLICY owner_workspace_threads_service ON owner_workspace_threads
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON owner_workspace_threads TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- Link conversation sessions to a workspace Thread and track archived conversations.
ALTER TABLE owner_agent_sessions
  ADD COLUMN IF NOT EXISTS thread_id text REFERENCES owner_workspace_threads(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS archived_at timestamptz;

CREATE INDEX IF NOT EXISTS owner_agent_sessions_thread_idx
  ON owner_agent_sessions (owner_user_id, server_id, thread_id)
  WHERE thread_id IS NOT NULL;

-- Backfill one default "General" thread for every existing workspace without one.
INSERT INTO owner_workspace_threads (id, server_id, owner_user_id, workspace_id, name, is_default, revision)
SELECT
  'thr_default_' || w.id,
  w.server_id,
  w.owner_user_id,
  w.id,
  'General',
  true,
  1
FROM owner_workspaces w
WHERE NOT EXISTS (
  SELECT 1 FROM owner_workspace_threads t
  WHERE t.workspace_id = w.id
)
ON CONFLICT DO NOTHING;

-- Attach existing sessions without a thread_id to their workspace's default thread.
UPDATE owner_agent_sessions s
SET thread_id = t.id
FROM owner_workspace_threads t
WHERE s.thread_id IS NULL
  AND t.workspace_id = s.workspace_id
  AND t.is_default = true;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP INDEX IF EXISTS owner_agent_sessions_thread_idx;
ALTER TABLE owner_agent_sessions
  DROP COLUMN IF EXISTS archived_at,
  DROP COLUMN IF EXISTS thread_id;
DROP TABLE IF EXISTS owner_workspace_threads;
