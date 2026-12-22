-- +goose Up
-- Remove the retired friendships table; direct messages require shared Space membership and are checked against user_blocks.
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS friendships;

-- +goose Down
SELECT 1;
