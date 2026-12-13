-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_conversations ADD COLUMN IF NOT EXISTS repository_url text;
ALTER TABLE space_conversations ADD COLUMN IF NOT EXISTS repository_default_branch text;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_repository_url_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_repository_url_check CHECK (
    repository_url IS NULL OR (kind = 'agent' AND octet_length(repository_url) BETWEEN 1 AND 2048));
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_repository_default_branch_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_repository_default_branch_check CHECK (
    repository_default_branch IS NULL
    OR (repository_url IS NOT NULL AND octet_length(repository_default_branch) BETWEEN 1 AND 255));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_repository_default_branch_check;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_repository_url_check;
ALTER TABLE space_conversations DROP COLUMN IF EXISTS repository_default_branch;
ALTER TABLE space_conversations DROP COLUMN IF EXISTS repository_url;
