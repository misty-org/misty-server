-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_projects DROP CONSTRAINT IF EXISTS space_projects_github_repo_check;
ALTER TABLE space_projects ALTER COLUMN github_repo SET DEFAULT '';
ALTER TABLE space_projects ADD CONSTRAINT space_projects_github_repo_check
    CHECK (github_repo = '' OR github_repo ~ '^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$');
DROP INDEX IF EXISTS space_projects_repo;
CREATE INDEX space_projects_repo ON space_projects(lower(github_repo)) WHERE github_repo <> '';

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DELETE FROM space_projects WHERE github_repo = '';
DROP INDEX IF EXISTS space_projects_repo;
CREATE INDEX space_projects_repo ON space_projects(lower(github_repo));
ALTER TABLE space_projects DROP CONSTRAINT IF EXISTS space_projects_github_repo_check;
ALTER TABLE space_projects ALTER COLUMN github_repo DROP DEFAULT;
ALTER TABLE space_projects ADD CONSTRAINT space_projects_github_repo_check
    CHECK (github_repo ~ '^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$');
