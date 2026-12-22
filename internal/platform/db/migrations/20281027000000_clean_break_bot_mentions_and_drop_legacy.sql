-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Owner-scoped Bot @mentions inside Space chats (private by default, explicit reviewed publish).
CREATE TABLE IF NOT EXISTS owner_bot_mentions (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  bot_id text NOT NULL REFERENCES owner_bots(id) ON DELETE CASCADE,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  conversation_id text,
  source_message_id text NOT NULL CHECK (char_length(source_message_id) BETWEEN 1 AND 128),
  status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'draft_ready', 'published', 'dismissed')),
  draft_body text NOT NULL DEFAULT '',
  published_message_id text,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (owner_user_id, bot_id, space_id, source_message_id)
);

CREATE INDEX IF NOT EXISTS owner_bot_mentions_owner_bot_idx
  ON owner_bot_mentions (owner_user_id, bot_id, created_at DESC);

CREATE INDEX IF NOT EXISTS owner_bot_mentions_space_idx
  ON owner_bot_mentions (space_id, source_message_id);

ALTER TABLE owner_bot_mentions ENABLE ROW LEVEL SECURITY;
ALTER TABLE owner_bot_mentions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS owner_bot_mentions_service ON owner_bot_mentions;
CREATE POLICY owner_bot_mentions_service ON owner_bot_mentions
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON owner_bot_mentions TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- Clean break: drop superseded legacy system tables.
-- (Existing applied migrations remain untouched.)
DROP TABLE IF EXISTS space_agent_mentions CASCADE;
DROP TABLE IF EXISTS space_guest_links CASCADE;
DROP TABLE IF EXISTS space_agent_queue CASCADE;
DROP TABLE IF EXISTS space_agent_leases CASCADE;
DROP TABLE IF EXISTS space_agent_thread_chunks CASCADE;
DROP TABLE IF EXISTS space_agent_thread_entries CASCADE;
DROP TABLE IF EXISTS space_agent_thread_manifests CASCADE;
DROP TABLE IF EXISTS space_agent_thread_members CASCADE;
DROP TABLE IF EXISTS space_agent_thread_reactions CASCADE;
DROP TABLE IF EXISTS space_agent_thread_reads CASCADE;
DROP TABLE IF EXISTS agent_thread_creation_requests CASCADE;
DROP TABLE IF EXISTS space_agent_threads CASCADE;
DROP TABLE IF EXISTS space_memory_files CASCADE;
DROP TABLE IF EXISTS global_chat_agents CASCADE;
DROP TABLE IF EXISTS global_chat_members CASCADE;
DROP TABLE IF EXISTS global_messages CASCADE;
DROP TABLE IF EXISTS global_chats CASCADE;
DROP TABLE IF EXISTS agent_installations CASCADE;
DROP TABLE IF EXISTS agent_publications CASCADE;
DROP TABLE IF EXISTS personal_agent_identities CASCADE;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS owner_bot_mentions;
