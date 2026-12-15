-- +goose Up
ALTER TABLE personal_agent_identities ADD COLUMN portrait text NOT NULL DEFAULT '' CHECK (portrait IN ('', 'scout', 'pip'));
ALTER TABLE agent_publications ADD COLUMN portrait text NOT NULL DEFAULT '' CHECK (portrait IN ('', 'scout', 'pip'));

-- +goose Down
ALTER TABLE agent_publications DROP COLUMN portrait;
ALTER TABLE personal_agent_identities DROP COLUMN portrait;
