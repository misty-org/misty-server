-- +goose Up
-- Personal placement lives on the device. A shared Space thread is archived
-- only for this reader, independently of pin, snooze and completion.
ALTER TABLE space_agent_thread_reads ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS space_agent_thread_reads_archive
    ON space_agent_thread_reads (user_id, archived_at DESC, thread_id)
    WHERE archived_at IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS space_agent_thread_reads_archive;
ALTER TABLE space_agent_thread_reads DROP COLUMN IF EXISTS archived_at;
