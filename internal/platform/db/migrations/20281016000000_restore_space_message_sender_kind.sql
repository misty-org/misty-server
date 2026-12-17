-- +goose Up
ALTER TABLE space_messages
  ADD COLUMN IF NOT EXISTS sender_kind text NOT NULL DEFAULT 'person'
    CONSTRAINT space_messages_sender_kind_check CHECK (sender_kind IN ('person', 'agent', 'system')),
  ADD COLUMN IF NOT EXISTS sender_agent_id text;

UPDATE space_messages
  SET sender_kind = 'agent',
      sender_agent_id = COALESCE(NULLIF(agent_author->>'agent_id', ''), sender_agent_id)
  WHERE agent_author IS NOT NULL;

CREATE INDEX IF NOT EXISTS space_messages_sender_agent_idx
  ON space_messages(space_id, sender_agent_id)
  WHERE sender_agent_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS space_messages_sender_agent_idx;
ALTER TABLE space_messages
  DROP COLUMN IF EXISTS sender_agent_id,
  DROP COLUMN IF EXISTS sender_kind;
