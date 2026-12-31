-- +goose Up
CREATE TABLE IF NOT EXISTS space_scheduled_messages (
  id text PRIMARY KEY,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  conversation_id text REFERENCES space_conversations(id) ON DELETE CASCADE,
  thread_root_id text REFERENCES space_messages(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  content jsonb NOT NULL,
  artifact_ids text[] NOT NULL DEFAULT '{}',
  attachment_ids text[] NOT NULL DEFAULT '{}',
  reply_to_message_id text,
  silent boolean NOT NULL DEFAULT false,
  send_at timestamptz NOT NULL,
  status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed', 'cancelled')),
  error_text text NOT NULL DEFAULT '',
  sent_message_id text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS space_scheduled_messages_due_idx
  ON space_scheduled_messages (status, send_at) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS space_scheduled_messages_user_idx
  ON space_scheduled_messages (user_id, send_at);

ALTER TABLE space_scheduled_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_scheduled_messages FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS space_scheduled_messages_owner ON space_scheduled_messages;
CREATE POLICY space_scheduled_messages_owner ON space_scheduled_messages
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service() OR user_id = misty_rls_user_id());

CREATE TABLE IF NOT EXISTS space_message_reminders (
  id text PRIMARY KEY,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  conversation_id text REFERENCES space_conversations(id) ON DELETE CASCADE,
  message_id text NOT NULL REFERENCES space_messages(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  note text NOT NULL DEFAULT '',
  remind_at timestamptz NOT NULL,
  fired_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS space_message_reminders_due_idx
  ON space_message_reminders (remind_at) WHERE fired_at IS NULL;
CREATE INDEX IF NOT EXISTS space_message_reminders_user_idx
  ON space_message_reminders (user_id, remind_at);

ALTER TABLE space_message_reminders ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_message_reminders FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS space_message_reminders_owner ON space_message_reminders;
CREATE POLICY space_message_reminders_owner ON space_message_reminders
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service() OR user_id = misty_rls_user_id());

-- +goose Down
DROP TABLE IF EXISTS space_message_reminders;
DROP TABLE IF EXISTS space_scheduled_messages;
