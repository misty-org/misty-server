-- +goose Up
SELECT set_config('app.rls_mode','service',true);
-- Human conversations have their own audience and never participate in
-- Space permission inheritance. Each unordered pair has one friendship.
CREATE TABLE friendships (
 low_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 high_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 requested_by text NOT NULL,
 accepted boolean NOT NULL DEFAULT false,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(low_id,high_id),
 CHECK(low_id<high_id AND requested_by IN (low_id,high_id))
);
CREATE INDEX friendships_incoming ON friendships(high_id);

CREATE TABLE global_chats (
 id text PRIMARY KEY,
 title text NOT NULL CHECK(char_length(title)<=80),
 pair_key text UNIQUE,
 last_seq bigint NOT NULL DEFAULT 0,
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE global_chat_members (
 chat_id text NOT NULL REFERENCES global_chats(id) ON DELETE CASCADE,
 user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 read_seq bigint NOT NULL DEFAULT 0 CHECK(read_seq>=0),
 joined_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(chat_id,user_id)
);
CREATE INDEX global_chat_members_user ON global_chat_members(user_id,chat_id);

CREATE TABLE global_messages (
 id text PRIMARY KEY,
 chat_id text NOT NULL REFERENCES global_chats(id) ON DELETE CASCADE,
 sender_user_id text REFERENCES users(id) ON DELETE SET NULL,
 seq bigint NOT NULL CHECK(seq>0),
 body bytea NOT NULL,
 client_nonce text NOT NULL,
 fingerprint text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(chat_id,seq),
 UNIQUE(chat_id,sender_user_id,client_nonce)
);
CREATE INDEX global_messages_sender ON global_messages(sender_user_id);
CREATE TABLE global_reactions (
 message_id text NOT NULL REFERENCES global_messages(id) ON DELETE CASCADE,
 user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 emoji text NOT NULL,
 PRIMARY KEY(message_id,user_id,emoji)
);
CREATE TABLE global_attachments (
 id text PRIMARY KEY,
 message_id text NOT NULL REFERENCES global_messages(id) ON DELETE CASCADE,
 name text NOT NULL,
 mime text NOT NULL,
 byte_size bigint NOT NULL CHECK(byte_size>0),
 blob_key text NOT NULL REFERENCES library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT
);
CREATE INDEX global_attachments_blob ON global_attachments(blob_key);
CREATE INDEX global_attachments_message ON global_attachments(message_id);

CREATE TABLE global_chat_agents (
 chat_id text PRIMARY KEY REFERENCES global_chats(id) ON DELETE CASCADE,
 publication_id text NOT NULL REFERENCES agent_publications(id) ON DELETE CASCADE,
 invited_by text NOT NULL,
 join_seq bigint NOT NULL CHECK(join_seq>=0),
 FOREIGN KEY(chat_id,invited_by) REFERENCES global_chat_members(chat_id,user_id) ON DELETE CASCADE
);
-- +goose StatementBegin
DO $$
DECLARE item text;
BEGIN
 FOREACH item IN ARRAY ARRAY['friendships','global_chats','global_chat_members','global_messages','global_reactions','global_attachments','global_chat_agents'] LOOP
  EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY',item);
  EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY',item);
  EXECUTE format('CREATE POLICY service_only ON %I USING(misty_rls_is_service()) WITH CHECK(misty_rls_is_service())',item);
  IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
   EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE ON %I TO misty_app',item);
  END IF;
 END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Retain private conversation history on feature rollback.
SELECT 1;
