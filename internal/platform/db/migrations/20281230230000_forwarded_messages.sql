-- +goose Up
ALTER TABLE space_messages
  ADD COLUMN IF NOT EXISTS forwarded_from_message_id text REFERENCES space_messages(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS forwarded_from_conversation_id text,
  ADD COLUMN IF NOT EXISTS forwarded_from_sender_name text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS forwarded_from_preview text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS forwarded_from_created_at timestamptz;

-- +goose Down
ALTER TABLE space_messages
  DROP COLUMN IF EXISTS forwarded_from_created_at,
  DROP COLUMN IF EXISTS forwarded_from_preview,
  DROP COLUMN IF EXISTS forwarded_from_sender_name,
  DROP COLUMN IF EXISTS forwarded_from_conversation_id,
  DROP COLUMN IF EXISTS forwarded_from_message_id;
