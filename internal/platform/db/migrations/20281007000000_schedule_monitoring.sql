-- +goose Up
-- Ending the owner's watch is independent of the message and lease lifecycle.
ALTER TABLE space_schedule_attempts ADD COLUMN canceled_at timestamptz
    CHECK (canceled_at IS NULL OR queued);

-- +goose Down
ALTER TABLE space_schedule_attempts DROP COLUMN canceled_at;
