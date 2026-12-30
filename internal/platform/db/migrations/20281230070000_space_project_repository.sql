-- +goose Up
ALTER TABLE public.space_projects
  ADD COLUMN IF NOT EXISTS repository_url text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS repository_default_branch text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE public.space_projects
  DROP COLUMN IF EXISTS repository_default_branch,
  DROP COLUMN IF EXISTS repository_url;
