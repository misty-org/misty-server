-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agents DROP CONSTRAINT space_agents_instructions_check;

UPDATE space_agents
    SET instructions = CASE WHEN btrim(instructions) = '' THEN btrim(soul) ELSE btrim(soul) || E'\n\n' || instructions END
    WHERE btrim(soul) <> '';

ALTER TABLE space_agents
    ADD CONSTRAINT space_agents_instructions_check CHECK (char_length(instructions) <= 100000),
    DROP COLUMN soul;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE space_agents
    ADD COLUMN soul text NOT NULL DEFAULT '',
    ADD CONSTRAINT space_agents_soul_check CHECK (char_length(soul) <= 100000);
