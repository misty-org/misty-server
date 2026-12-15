-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check
    CHECK (kind IN ('person','agent','move','report','comment'));

-- +goose Down
-- Refuse a destructive downgrade when comments exist. Converting them to prompts
-- would make a private human discussion eligible for replay to a provider.
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check
    CHECK (kind IN ('person','agent','move','report'));
