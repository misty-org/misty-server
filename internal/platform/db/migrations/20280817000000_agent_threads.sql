-- +goose Up
-- Sealed threads in agent channels (misty/docs/plans/agent-channels.md, step 3). An agent channel's conversation is a
-- set of threads, the first its main one; every message, queued message, title and engine session is sealed on the
-- device with the agent's Project key (MSC1), so the server keeps and relays bytes it can't read. Who sent and who ran
-- each message stays in the clear. One turn runs at a time per thread: the run lease belongs to one realtime connection
-- and ends with it. Every read and write is checked in code against the channel's permissions and the Project's
-- members; row security lets only the service in.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_agent_threads (
    id text PRIMARY KEY,
    space_id text NOT NULL,
    channel_id text NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
    maker_user_id text NOT NULL,
    main boolean NOT NULL DEFAULT false,
    open boolean NOT NULL DEFAULT true,
    epoch bigint CHECK (epoch >= 0),
    sealed bytea CHECK (octet_length(sealed) BETWEEN 12 AND 8192),
    sealed_by text,
    session_epoch bigint CHECK (session_epoch >= 0),
    session_sealed bytea CHECK (octet_length(session_sealed) BETWEEN 12 AND 262144),
    session_by text,
    session_version bigint NOT NULL DEFAULT 0 CHECK (session_version >= 0),
    last_seq bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((epoch IS NULL) = (sealed IS NULL) AND (sealed IS NULL) = (sealed_by IS NULL)),
    CHECK ((session_epoch IS NULL) = (session_sealed IS NULL) AND (session_sealed IS NULL) = (session_by IS NULL)),
    CHECK (open OR NOT main)
);
CREATE UNIQUE INDEX space_agent_threads_main ON space_agent_threads(channel_id) WHERE main;
CREATE INDEX space_agent_threads_channel ON space_agent_threads(channel_id, created_at);

CREATE TABLE space_agent_thread_members (
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    user_id text NOT NULL,
    added_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, user_id)
);
CREATE INDEX space_agent_thread_members_user ON space_agent_thread_members(user_id);

CREATE TABLE space_agent_messages (
    id text PRIMARY KEY,
    seq bigserial UNIQUE,
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    space_id text NOT NULL,
    sender_user_id text NOT NULL,
    runner_user_id text,
    kind text NOT NULL CHECK (kind IN ('person', 'agent')),
    reply_to text REFERENCES space_agent_messages(id) ON DELETE SET NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 12 AND 4194304),
    client_nonce text NOT NULL CHECK (char_length(client_nonce) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL DEFAULT now(),
    edited_at timestamptz,
    stopped_by text,
    CHECK ((kind = 'agent') = (runner_user_id IS NOT NULL))
);
CREATE INDEX space_agent_messages_thread ON space_agent_messages(thread_id, seq);
CREATE INDEX space_agent_messages_sender ON space_agent_messages(thread_id, sender_user_id);
CREATE UNIQUE INDEX space_agent_messages_nonce ON space_agent_messages(thread_id, sender_user_id, client_nonce);

CREATE TABLE space_agent_queue (
    id text PRIMARY KEY,
    position bigserial UNIQUE,
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    space_id text NOT NULL,
    sender_user_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 12 AND 65536),
    client_nonce text NOT NULL CHECK (char_length(client_nonce) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL DEFAULT now(),
    edited_at timestamptz
);
CREATE INDEX space_agent_queue_thread ON space_agent_queue(thread_id, position);
CREATE UNIQUE INDEX space_agent_queue_nonce ON space_agent_queue(thread_id, sender_user_id, client_nonce);

CREATE TABLE space_agent_thread_reads (
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    user_id text NOT NULL,
    read_seq bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, user_id)
);

CREATE TABLE space_agent_pins (
    message_id text PRIMARY KEY REFERENCES space_agent_messages(id) ON DELETE CASCADE,
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    pinned_by text NOT NULL,
    pinned_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_agent_pins_thread ON space_agent_pins(thread_id, pinned_at);

CREATE TABLE space_agent_leases (
    thread_id text PRIMARY KEY REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    user_id text NOT NULL,
    connection_id text NOT NULL CHECK (char_length(connection_id) BETWEEN 1 AND 128),
    message_id text NOT NULL REFERENCES space_agent_messages(id) ON DELETE CASCADE,
    turn_id text REFERENCES space_agent_messages(id) ON DELETE SET NULL,
    stopped_by text,
    granted_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_agent_leases_connection ON space_agent_leases(connection_id);

-- +goose StatementBegin
DO $$
DECLARE
    item text;
BEGIN
    FOREACH item IN ARRAY ARRAY['space_agent_threads', 'space_agent_thread_members', 'space_agent_messages',
        'space_agent_queue', 'space_agent_thread_reads', 'space_agent_pins', 'space_agent_leases'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', item);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', item);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())',
            item || '_service', item);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', item);
        END IF;
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT USAGE ON SEQUENCE space_agent_messages_seq_seq TO misty_app;
        GRANT USAGE ON SEQUENCE space_agent_queue_position_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'drive', 'artifact', 'agent_thread'));

-- +goose StatementBegin
CREATE FUNCTION misty_release_agent_thread_storage() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'public', 'pg_temp'
AS $$
DECLARE
    released bigint;
BEGIN
    WITH gone AS (
        UPDATE space_storage_contributions SET state = 'released', released_at = now(), updated_at = now()
         WHERE space_id = OLD.space_id AND source_kind = 'agent_thread' AND source_id = OLD.id
           AND state IN ('active', 'recovery')
        RETURNING logical_bytes)
    SELECT COALESCE(sum(logical_bytes), 0) INTO released FROM gone;
    IF released > 0 THEN
        UPDATE space_storage_usage SET used_bytes = GREATEST(0, used_bytes - released), version = version + 1,
               updated_at = now()
         WHERE space_id = OLD.space_id;
    END IF;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_agent_threads_release_storage AFTER DELETE ON space_agent_threads
    FOR EACH ROW EXECUTE FUNCTION misty_release_agent_thread_storage();

INSERT INTO space_agent_threads(id, space_id, channel_id, maker_user_id, main, open)
SELECT 'agent_thread_' || md5(c.id), c.space_id, c.id, c.created_by_user_id, true, true
  FROM space_conversations c
 WHERE c.kind = 'agent'
   AND NOT EXISTS (SELECT 1 FROM space_agent_threads t WHERE t.channel_id = c.id AND t.main);

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_agent_leases;
DROP TABLE IF EXISTS space_agent_pins;
DROP TABLE IF EXISTS space_agent_thread_reads;
DROP TABLE IF EXISTS space_agent_queue;
DROP TABLE IF EXISTS space_agent_messages;
DROP TABLE IF EXISTS space_agent_thread_members;
DROP TABLE IF EXISTS space_agent_threads;
DROP FUNCTION IF EXISTS misty_release_agent_thread_storage();
DELETE FROM space_storage_contributions WHERE source_kind = 'agent_thread';
ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'drive', 'artifact'));
