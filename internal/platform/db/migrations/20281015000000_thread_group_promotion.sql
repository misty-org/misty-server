-- +goose Up
-- Allow group promotion of multiple idle Personal threads into one project.
DROP INDEX IF EXISTS promoted_project_thread;
CREATE INDEX promoted_project_threads ON space_agent_threads(promoted_project_id)
  WHERE promoted_project_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS promoted_project_threads;
CREATE UNIQUE INDEX promoted_project_thread ON space_agent_threads(promoted_project_id)
  WHERE promoted_project_id IS NOT NULL;
