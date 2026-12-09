-- +goose Up
ALTER TABLE space_projects
  ADD COLUMN IF NOT EXISTS repository_url TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS repository_default_branch TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE space_projects
  DROP COLUMN IF EXISTS repository_default_branch,
  DROP COLUMN IF EXISTS repository_url;
