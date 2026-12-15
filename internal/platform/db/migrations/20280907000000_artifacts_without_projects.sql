-- +goose Up
ALTER TABLE space_artifacts DROP CONSTRAINT IF EXISTS space_artifacts_project_fk;
DROP INDEX IF EXISTS space_artifacts_project_idx;
ALTER TABLE space_artifacts DROP COLUMN IF EXISTS project_id;

-- +goose Down
ALTER TABLE space_artifacts ADD COLUMN IF NOT EXISTS project_id text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS space_artifacts_project_idx ON space_artifacts(space_id, project_id, updated_at DESC) WHERE project_id <> '';
