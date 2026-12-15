-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

INSERT INTO space_memory_files (id, space_id, channel_id, owner_handle, name, content, updated_by, updated_by_name, updated_by_agent, version, updated_at)
SELECT 'mem_' || gen_random_uuid()::text, m.space_id, NULL, '', 'core-memories.md',
       E'# Core memories\n\n' || string_agg('- ' || m.title || ': ' || m.content, E'\n' ORDER BY m.created_at),
       s.owner_user_id, '', '', 1, now()
  FROM space_core_memories m
  JOIN spaces s ON s.id = m.space_id
 GROUP BY m.space_id, s.owner_user_id
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM space_memory_files WHERE name = 'core-memories.md' AND channel_id IS NULL;
