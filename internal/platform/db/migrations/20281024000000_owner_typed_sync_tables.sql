-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Typed owner-scoped workspaces (owner_user_id is immutable on updates).
CREATE TABLE IF NOT EXISTS owner_workspaces (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (char_length(device_id) BETWEEN 1 AND 128),
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 256),
  metadata_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  archived_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_workspaces_owner_server_device_idx
  ON owner_workspaces (owner_user_id, server_id, device_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_owner_workspaces_immutable_owner() RETURNS trigger AS $$
BEGIN
  IF NEW.owner_user_id IS DISTINCT FROM OLD.owner_user_id THEN
    RAISE EXCEPTION 'owner_user_id is immutable on owner_workspaces';
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS owner_workspaces_immutable_owner ON owner_workspaces;
CREATE TRIGGER owner_workspaces_immutable_owner
  BEFORE UPDATE ON owner_workspaces
  FOR EACH ROW EXECUTE FUNCTION misty_owner_workspaces_immutable_owner();

-- Typed owner-scoped agent sessions.
CREATE TABLE IF NOT EXISTS owner_agent_sessions (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  workspace_id text NOT NULL REFERENCES owner_workspaces(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (char_length(device_id) BETWEEN 1 AND 128),
  engine_id text NOT NULL CHECK (char_length(engine_id) BETWEEN 1 AND 128),
  title text NOT NULL DEFAULT '',
  status text NOT NULL DEFAULT 'idle',
  active_run_id text,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_agent_sessions_owner_server_ws_idx
  ON owner_agent_sessions (owner_user_id, server_id, workspace_id);

-- Typed owner-scoped run requests (idempotent by owner_user_id + request_id).
CREATE TABLE IF NOT EXISTS owner_run_requests (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  request_id text NOT NULL CHECK (char_length(request_id) BETWEEN 1 AND 128),
  request_hash text NOT NULL CHECK (char_length(request_hash) BETWEEN 1 AND 256),
  session_id text NOT NULL REFERENCES owner_agent_sessions(id) ON DELETE CASCADE,
  workspace_id text NOT NULL CHECK (char_length(workspace_id) BETWEEN 1 AND 128),
  device_id text NOT NULL CHECK (char_length(device_id) BETWEEN 1 AND 128),
  actor_kind text NOT NULL DEFAULT 'human',
  bot_id text,
  bot_task_id text,
  state text NOT NULL DEFAULT 'accepted',
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (owner_user_id, request_id)
);

CREATE INDEX IF NOT EXISTS owner_run_requests_owner_session_idx
  ON owner_run_requests (owner_user_id, session_id, created_at DESC);

-- Ordered per-run event log (idempotent on run_id + seq).
CREATE TABLE IF NOT EXISTS owner_run_events (
  run_id text NOT NULL REFERENCES owner_run_requests(id) ON DELETE CASCADE,
  seq bigint NOT NULL CHECK (seq >= 1),
  kind text NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 128),
  payload_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (run_id, seq)
);

-- Owner-scoped bots.
CREATE TABLE IF NOT EXISTS owner_bots (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  home_device_id text NOT NULL CHECK (char_length(home_device_id) BETWEEN 1 AND 128),
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 256),
  avatar text NOT NULL DEFAULT '',
  thread_id text NOT NULL CHECK (char_length(thread_id) BETWEEN 1 AND 128),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  archived_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_bots_owner_server_idx
  ON owner_bots (owner_user_id, server_id);

-- Bot delegations from a dedicated bot host to owner workspace devices.
CREATE TABLE IF NOT EXISTS owner_bot_delegations (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  bot_id text NOT NULL REFERENCES owner_bots(id) ON DELETE CASCADE,
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  parent_request_id text NOT NULL CHECK (char_length(parent_request_id) BETWEEN 1 AND 128),
  child_device_id text NOT NULL CHECK (char_length(child_device_id) BETWEEN 1 AND 128),
  child_workspace_id text NOT NULL CHECK (char_length(child_workspace_id) BETWEEN 1 AND 128),
  child_session_id text NOT NULL CHECK (char_length(child_session_id) BETWEEN 1 AND 128),
  child_run_id text NOT NULL CHECK (char_length(child_run_id) BETWEEN 1 AND 128),
  status text NOT NULL DEFAULT 'accepted',
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_bot_delegations_owner_bot_idx
  ON owner_bot_delegations (owner_user_id, bot_id, created_at DESC);

-- Owner-scoped scheduled workflows and workflow runs.
CREATE TABLE IF NOT EXISTS owner_workflows (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  bot_id text,
  target_device_id text NOT NULL CHECK (char_length(target_device_id) BETWEEN 1 AND 128),
  target_workspace_id text NOT NULL CHECK (char_length(target_workspace_id) BETWEEN 1 AND 128),
  name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 256),
  schedule_cron text NOT NULL DEFAULT '',
  timezone text NOT NULL DEFAULT 'UTC',
  retry_limit int NOT NULL DEFAULT 0 CHECK (retry_limit >= 0),
  missed_run_policy text NOT NULL DEFAULT 'skip',
  enabled boolean NOT NULL DEFAULT true,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_workflows_owner_server_idx
  ON owner_workflows (owner_user_id, server_id);

CREATE TABLE IF NOT EXISTS owner_workflow_runs (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  workflow_id text NOT NULL REFERENCES owner_workflows(id) ON DELETE CASCADE,
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  occurrence_id text NOT NULL CHECK (char_length(occurrence_id) BETWEEN 1 AND 128),
  status text NOT NULL DEFAULT 'pending',
  attempts int NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workflow_id, occurrence_id)
);

-- Private memory items (encrypted blob references) and explicit Space memory publications (schema ready for D08).
CREATE TABLE IF NOT EXISTS owner_memory_items (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  blob_id text NOT NULL REFERENCES encrypted_personal_blobs(id) ON DELETE CASCADE,
  visibility text NOT NULL DEFAULT 'private' CHECK (visibility = 'private'),
  source_ref text NOT NULL DEFAULT '',
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  superseded_by text,
  expires_at timestamptz,
  deleted_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS owner_memory_items_owner_server_idx
  ON owner_memory_items (owner_user_id, server_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS space_memory_publications (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  published_by text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  title text NOT NULL,
  body text NOT NULL,
  source_ref text NOT NULL DEFAULT '',
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  superseded_by text,
  expires_at timestamptz,
  withdrawn_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS space_memory_publications_space_idx
  ON space_memory_publications (space_id, updated_at DESC);

-- Enable and force RLS across all new tables.
-- +goose StatementBegin
DO $$
DECLARE
  tbl text;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'owner_workspaces',
    'owner_agent_sessions',
    'owner_run_requests',
    'owner_run_events',
    'owner_bots',
    'owner_bot_delegations',
    'owner_workflows',
    'owner_workflow_runs',
    'owner_memory_items'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS %I ON %I', tbl || '_service', tbl);
    EXECUTE format(
      'CREATE POLICY %I ON %I USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service())',
      tbl || '_service', tbl
    );
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
      EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', tbl);
    END IF;
  END LOOP;
END
$$;
-- +goose StatementEnd

ALTER TABLE space_memory_publications ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_memory_publications FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS space_memory_publications_member ON space_memory_publications;
CREATE POLICY space_memory_publications_member ON space_memory_publications
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON space_memory_publications TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_memory_publications;
DROP TABLE IF EXISTS owner_memory_items;
DROP TABLE IF EXISTS owner_workflow_runs;
DROP TABLE IF EXISTS owner_workflows;
DROP TABLE IF EXISTS owner_bot_delegations;
DROP TABLE IF EXISTS owner_bots;
DROP TABLE IF EXISTS owner_run_events;
DROP TABLE IF EXISTS owner_run_requests;
DROP TABLE IF EXISTS owner_agent_sessions;
DROP TRIGGER IF EXISTS owner_workspaces_immutable_owner ON owner_workspaces;
DROP FUNCTION IF EXISTS misty_owner_workspaces_immutable_owner();
DROP TABLE IF EXISTS owner_workspaces;
