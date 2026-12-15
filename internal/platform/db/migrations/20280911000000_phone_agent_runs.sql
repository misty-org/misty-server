-- +goose Up
ALTER TABLE space_agent_queue ADD COLUMN host_only BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX push_outbox_waiting_turn ON push_outbox(collapse) WHERE code = 'turn.waiting';

-- +goose Down
DROP INDEX push_outbox_waiting_turn;
ALTER TABLE space_agent_queue DROP COLUMN host_only;
