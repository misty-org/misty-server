-- +goose Up
CREATE TABLE IF NOT EXISTS user_saved_messages (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  conversation_id text REFERENCES space_conversations(id) ON DELETE CASCADE,
  message_id text NOT NULL REFERENCES space_messages(id) ON DELETE CASCADE,
  note text NOT NULL DEFAULT '',
  saved_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, message_id)
);

CREATE INDEX IF NOT EXISTS user_saved_messages_user_idx
  ON user_saved_messages (user_id, saved_at DESC);

ALTER TABLE user_saved_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_saved_messages FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS user_saved_messages_owner ON user_saved_messages;
CREATE POLICY user_saved_messages_owner ON user_saved_messages
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service() OR user_id = misty_rls_user_id());

-- +goose Down
DROP TABLE IF EXISTS user_saved_messages;
