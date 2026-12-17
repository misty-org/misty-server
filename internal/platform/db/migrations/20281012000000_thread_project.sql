-- +goose Up
-- Promotion keeps a single managed thread in place. Project deletion removes
-- only the link. The existing service-only thread policies still apply.
CREATE UNIQUE INDEX space_projects_thread_scope ON space_projects(space_id,id);
ALTER TABLE space_agent_threads ADD COLUMN promoted_project_id text,
  ADD CONSTRAINT promoted_project_scope FOREIGN KEY (space_id,promoted_project_id)
    REFERENCES space_projects(space_id,id) ON DELETE SET NULL (promoted_project_id),
  ADD CONSTRAINT promoted_private_thread CHECK (promoted_project_id IS NULL OR
    (personal_agent_id IS NULL AND general_space_ref IS NULL AND NOT imported AND space_id IS NOT NULL));
CREATE UNIQUE INDEX promoted_project_thread ON space_agent_threads(promoted_project_id)
  WHERE promoted_project_id IS NOT NULL;

-- +goose Down
-- Leave every resulting project and conversation intact.
ALTER TABLE space_agent_threads DROP COLUMN promoted_project_id;
DROP INDEX space_projects_thread_scope;
