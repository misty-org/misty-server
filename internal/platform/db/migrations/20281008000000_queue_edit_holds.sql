-- +goose Up
-- One editor per queued turn. Never persist an in-progress draft.
ALTER TABLE space_agent_queue ADD COLUMN edit_hold_id uuid,
    ADD COLUMN edit_hold_until timestamptz,
    ADD CONSTRAINT space_agent_queue_hold_pair CHECK ((edit_hold_id IS NULL) = (edit_hold_until IS NULL));
CREATE INDEX space_agent_queue_expiring_edits ON space_agent_queue (edit_hold_until, thread_id)
    WHERE edit_hold_until IS NOT NULL;

-- +goose Down
DROP INDEX space_agent_queue_expiring_edits;
ALTER TABLE space_agent_queue DROP CONSTRAINT space_agent_queue_hold_pair,
    DROP COLUMN edit_hold_id, DROP COLUMN edit_hold_until;
