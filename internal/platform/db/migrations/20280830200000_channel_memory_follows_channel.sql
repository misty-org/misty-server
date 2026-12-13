-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_memory_files ALTER COLUMN channel_id DROP NOT NULL, ALTER COLUMN channel_id DROP DEFAULT;
UPDATE space_memory_files SET channel_id = NULL WHERE channel_id = '';
DELETE FROM space_memory_files m
 WHERE m.channel_id IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM space_conversations c WHERE c.id = m.channel_id AND c.space_id = m.space_id);
ALTER TABLE space_memory_files DROP CONSTRAINT IF EXISTS space_memory_files_channel_fkey;
ALTER TABLE space_memory_files ADD CONSTRAINT space_memory_files_channel_fkey
    FOREIGN KEY (channel_id) REFERENCES space_conversations(id) ON DELETE CASCADE;
DROP INDEX IF EXISTS space_memory_files_unique_path;
CREATE UNIQUE INDEX space_memory_files_unique_path
    ON space_memory_files (space_id, channel_id, owner_handle, name) NULLS NOT DISTINCT;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_memory_files DROP CONSTRAINT IF EXISTS space_memory_files_channel_fkey;
DROP INDEX IF EXISTS space_memory_files_unique_path;
UPDATE space_memory_files SET channel_id = '' WHERE channel_id IS NULL;
ALTER TABLE space_memory_files ALTER COLUMN channel_id SET DEFAULT '', ALTER COLUMN channel_id SET NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS space_memory_files_unique_path
    ON space_memory_files (space_id, channel_id, owner_handle, name);
