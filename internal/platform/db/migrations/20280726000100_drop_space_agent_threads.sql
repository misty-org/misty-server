-- +goose Up
-- Agents keep no threads of their own in a shared Space any more: people mention them in the Space's own
-- channels and threads (misty/docs/plans/agent-membership.md), so the published per-agent threads go.
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_agent_thread_reactions;
DROP TABLE IF EXISTS space_agent_thread_entries;
DROP TABLE IF EXISTS space_agent_threads;

-- +goose Down
SELECT 1;
