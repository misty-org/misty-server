-- +goose Up
ALTER TABLE space_agent_thread_reads
  ADD COLUMN IF NOT EXISTS settled_at TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS snoozed_until TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS group_name TEXT;

-- +goose Down
ALTER TABLE space_agent_thread_reads
  DROP COLUMN IF EXISTS group_name,
  DROP COLUMN IF EXISTS snoozed_until,
  DROP COLUMN IF EXISTS settled_at;
