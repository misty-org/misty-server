-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS collab_file_state;
DELETE FROM collab_rooms WHERE options ? 'file' AND NOT options @> '{"sealed": true}'::jsonb;

-- +goose Down
SELECT 1;
