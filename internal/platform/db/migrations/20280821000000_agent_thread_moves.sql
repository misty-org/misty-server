-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check CHECK (kind IN ('person', 'agent', 'move'));
ALTER TABLE space_agent_messages ALTER COLUMN epoch DROP NOT NULL;
ALTER TABLE space_agent_messages ALTER COLUMN sealed DROP NOT NULL;
ALTER TABLE space_agent_messages ADD COLUMN move_to text CHECK (char_length(move_to) BETWEEN 1 AND 128);
ALTER TABLE space_agent_messages ADD COLUMN move_version bigint CHECK (move_version >= 1);
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_move CHECK (
    (kind = 'move') = (move_to IS NOT NULL)
    AND (move_to IS NULL) = (move_version IS NULL)
    AND (kind = 'move') = (sealed IS NULL)
    AND (epoch IS NULL) = (sealed IS NULL));

ALTER TABLE space_agent_leases ADD COLUMN move boolean NOT NULL DEFAULT false;
ALTER TABLE space_agent_leases DROP CONSTRAINT space_agent_leases_import;
ALTER TABLE space_agent_leases ADD CONSTRAINT space_agent_leases_import
    CHECK ((import OR move) = (message_id IS NULL) AND NOT (import AND move));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DELETE FROM space_agent_leases WHERE move;
ALTER TABLE space_agent_leases DROP CONSTRAINT space_agent_leases_import;
ALTER TABLE space_agent_leases ADD CONSTRAINT space_agent_leases_import CHECK (import = (message_id IS NULL));
ALTER TABLE space_agent_leases DROP COLUMN move;

DELETE FROM space_agent_messages WHERE kind = 'move';
ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_move;
ALTER TABLE space_agent_messages DROP COLUMN move_version;
ALTER TABLE space_agent_messages DROP COLUMN move_to;
ALTER TABLE space_agent_messages ALTER COLUMN sealed SET NOT NULL;
ALTER TABLE space_agent_messages ALTER COLUMN epoch SET NOT NULL;
ALTER TABLE space_agent_messages DROP CONSTRAINT space_agent_messages_kind_check;
ALTER TABLE space_agent_messages ADD CONSTRAINT space_agent_messages_kind_check CHECK (kind IN ('person', 'agent'));
