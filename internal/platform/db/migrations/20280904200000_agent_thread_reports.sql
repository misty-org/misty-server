-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check CHECK (kind IN ('person', 'agent', 'move', 'report'));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM space_agent_messages WHERE kind = 'report';
ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check CHECK (kind IN ('person', 'agent', 'move'));
