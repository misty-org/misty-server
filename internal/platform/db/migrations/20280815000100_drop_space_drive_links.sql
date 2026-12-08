-- +goose Up
-- The Space's Drive links go (misty/docs/plans/refocus.md, §4.4): artifacts are the one shared place.
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS space_resolve_tickets;
DROP TABLE IF EXISTS space_nodes;

-- +goose Down
SELECT 1;
