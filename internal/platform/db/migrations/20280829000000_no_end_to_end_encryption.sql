-- +goose Up
-- Nothing is sealed on the devices any more (plans/agents-t3-code-herdr.md, step 2). Project and Space keys, MLS, device
-- trust, epochs and the recovery key go. Agent threads, their folders, artifacts, live rooms and the agent mailbox
-- hold plain data; the server encrypts agent content at rest with a key derived from SPACE_LINK_ENCRYPTION_KEY, and
-- object storage encrypts its objects. Project memory goes: channel memory takes its place. Every sealed value is
-- ciphertext under keys this migration deletes, so none of it can be kept. The thread rows stay, since a channel's
-- main thread belongs to it.
SELECT set_config('app.rls_mode', 'service', true);

DROP TRIGGER IF EXISTS space_members_left_key_domains ON space_members;
-- +goose StatementBegin
DO $$
BEGIN
    IF to_regclass('key_domain_members') IS NOT NULL THEN
        EXECUTE 'DROP TRIGGER IF EXISTS key_domain_members_removed ON key_domain_members';
    END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS account_devices_removed_key_domains ON account_devices;
DROP TRIGGER IF EXISTS account_devices_rekeyed_key_domains ON account_devices;
DROP TRIGGER IF EXISTS project_members_removed ON project_members;
DROP TRIGGER IF EXISTS account_devices_removed ON account_devices;
DROP TRIGGER IF EXISTS account_devices_rekeyed ON account_devices;
DROP FUNCTION IF EXISTS misty_key_domains_member_left();
DROP FUNCTION IF EXISTS misty_key_domain_member_removed();
DROP FUNCTION IF EXISTS misty_key_domains_device_gone();
DROP FUNCTION IF EXISTS misty_rotate_key_domains_of(text);
DROP FUNCTION IF EXISTS misty_project_member_removed();
DROP FUNCTION IF EXISTS misty_device_removed();
DROP FUNCTION IF EXISTS misty_device_rekeyed();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM project_members WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    UPDATE project_members pm SET role = 'admin'
    FROM (SELECT DISTINCT ON (m.project_id) m.project_id, m.user_id FROM project_members m
          WHERE m.space_id = OLD.space_id AND NOT EXISTS (
              SELECT 1 FROM project_members a WHERE a.project_id = m.project_id AND a.role = 'admin')
          ORDER BY m.project_id, m.created_at, m.user_id) heir
    WHERE pm.project_id = heir.project_id AND pm.user_id = heir.user_id;
    DELETE FROM space_join_requests WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
DROP FUNCTION IF EXISTS misty_rotate_projects_of(text, text);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left_channels() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
    DELETE FROM space_conversation_members cm USING space_conversations c
     WHERE cm.conversation_id = c.id AND c.space_id = OLD.space_id AND cm.user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd

DROP TABLE IF EXISTS account_sealed_domain_keys, key_domain_epoch_history, key_domain_mls_messages, key_domain_members,
    key_domain_state, space_mls_welcomes, space_mls_messages, space_key_state, project_epoch_history,
    project_mls_messages, device_key_packages, account_sealed_project_keys, account_recovery_keys, project_key_state;

ALTER TABLE account_devices DROP COLUMN IF EXISTS certificate, DROP COLUMN IF EXISTS certificate_signature,
    DROP COLUMN IF EXISTS confirmed_by, DROP COLUMN IF EXISTS confirmed_at;
-- +goose StatementBegin
DO $$
DECLARE
    item text;
BEGIN
    FOR item IN SELECT conname FROM pg_constraint
                 WHERE conrelid = 'account_devices'::regclass AND contype = 'c'
                   AND pg_get_constraintdef(oid) LIKE '%platform%' LOOP
        EXECUTE format('ALTER TABLE account_devices DROP CONSTRAINT %I', item);
    END LOOP;
END $$;
-- +goose StatementEnd
ALTER TABLE account_devices ADD CONSTRAINT account_devices_platform_check
    CHECK (platform IN ('macos', 'windows', 'linux', 'ios', 'android'));

DELETE FROM space_agent_leases;
DELETE FROM space_agent_queue;
DELETE FROM space_agent_pins;
DELETE FROM space_agent_thread_reads;
DELETE FROM space_agent_messages;
DELETE FROM space_agent_thread_manifests;
DELETE FROM space_agent_thread_chunks;
UPDATE space_agent_threads SET last_seq = 0, session_version = 0, updated_at = now();
UPDATE space_agent_threads SET import_done_at = now() WHERE imported AND import_done_at IS NULL;

ALTER TABLE space_agent_threads DROP COLUMN IF EXISTS epoch, DROP COLUMN IF EXISTS sealed, DROP COLUMN IF EXISTS sealed_by,
    DROP COLUMN IF EXISTS session_epoch, DROP COLUMN IF EXISTS session_sealed, DROP COLUMN IF EXISTS session_by;
ALTER TABLE space_agent_threads
    ADD COLUMN title text CHECK (char_length(title) BETWEEN 1 AND 200),
    ADD COLUMN title_by text,
    ADD COLUMN session_state bytea CHECK (octet_length(session_state) BETWEEN 1 AND 262144 + 64),
    ADD COLUMN session_by text,
    ADD CONSTRAINT space_agent_threads_title_by CHECK ((title IS NULL) = (title_by IS NULL)),
    ADD CONSTRAINT space_agent_threads_session_by CHECK ((session_state IS NULL) = (session_by IS NULL));

ALTER TABLE space_agent_messages DROP CONSTRAINT IF EXISTS space_agent_messages_move;
ALTER TABLE space_agent_messages DROP COLUMN IF EXISTS epoch, DROP COLUMN IF EXISTS sealed;
ALTER TABLE space_agent_messages
    ADD COLUMN body bytea CHECK (octet_length(body) BETWEEN 1 AND 4194304 + 64),
    ADD CONSTRAINT space_agent_messages_move CHECK (
        (kind = 'move') = (move_to IS NOT NULL)
        AND (move_to IS NULL) = (move_version IS NULL)
        AND (kind = 'move') = (body IS NULL));

ALTER TABLE space_agent_queue DROP COLUMN IF EXISTS epoch, DROP COLUMN IF EXISTS sealed;
ALTER TABLE space_agent_queue ADD COLUMN body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 65536 + 64);

ALTER TABLE space_agent_thread_manifests DROP COLUMN IF EXISTS epoch, DROP COLUMN IF EXISTS sealed;
ALTER TABLE space_agent_thread_manifests ADD COLUMN body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 4194304 + 64);

ALTER TABLE space_agent_thread_chunks DROP COLUMN IF EXISTS epoch;
ALTER TABLE space_agent_thread_chunks DROP CONSTRAINT IF EXISTS space_agent_thread_chunks_byte_size_check;
ALTER TABLE space_agent_thread_chunks ADD CONSTRAINT space_agent_thread_chunks_byte_size_check
    CHECK (byte_size BETWEEN 1 AND 2097152);

UPDATE space_storage_contributions SET state = 'released', released_at = now(), updated_at = now()
 WHERE source_kind = 'agent_thread' AND state IN ('active', 'recovery');

DELETE FROM space_upload_reservations WHERE upload_id IN (SELECT id FROM space_library_uploads WHERE purpose = 'artifact');
DELETE FROM space_library_uploads WHERE purpose = 'artifact' AND state <> 'ready';
DELETE FROM space_storage_contributions WHERE source_kind = 'artifact';

CREATE TEMP TABLE misty_unsealed_retired_blobs (blob_key text PRIMARY KEY) ON COMMIT DROP;
INSERT INTO misty_unsealed_retired_blobs SELECT DISTINCT blob_key FROM space_artifact_versions ON CONFLICT DO NOTHING;

DELETE FROM collab_rooms WHERE options ? 'file' OR options @> '{"sealed": true}';
UPDATE space_messages SET artifact_ids = '{}'::text[] WHERE cardinality(artifact_ids) > 0;
DELETE FROM space_artifact_versions;
DELETE FROM space_artifacts;

WITH gone AS (
  UPDATE library_blobs b SET lifecycle_state = 'deleted', deleted_at = now(), version = b.version + 1, updated_at = now()
  FROM misty_unsealed_retired_blobs r
  WHERE b.r2_object_key = r.blob_key AND b.lifecycle_state = 'ready'
    AND NOT EXISTS (SELECT 1 FROM library_legal_holds h WHERE h.active AND h.target_kind = 'blob' AND h.target_id = b.id)
    AND NOT EXISTS (SELECT 1 FROM library_files f WHERE f.blob_id = b.id AND f.lifecycle_state NOT IN ('purging', 'deleted'))
    AND NOT EXISTS (SELECT 1 FROM library_derivatives d WHERE d.derivative_blob_id = b.id AND d.lifecycle_state <> 'deleted')
    AND NOT EXISTS (SELECT 1 FROM library_exports e WHERE e.export_blob_id = b.id AND e.state <> 'deleted')
  RETURNING b.r2_object_key
)
UPDATE space_library_uploads u SET state = 'deleted', version = u.version + 1, updated_at = now()
FROM gone WHERE u.object_key = gone.r2_object_key AND u.state = 'ready';
DELETE FROM space_library_uploads WHERE purpose = 'artifact';

UPDATE space_storage_usage u SET used_bytes = a.used, reserved_bytes = a.reserved, version = u.version + 1, updated_at = now()
FROM (
  SELECT s.space_id,
    COALESCE((SELECT sum(c.logical_bytes) FROM space_storage_contributions c
              WHERE c.space_id = s.space_id AND c.state IN ('active', 'recovery')), 0) AS used,
    COALESCE((SELECT sum(r.reserved_bytes) FROM space_upload_reservations r
              WHERE r.space_id = s.space_id AND r.state = 'active'), 0) AS reserved
  FROM space_storage_usage s
) a
WHERE u.space_id = a.space_id AND (u.used_bytes <> a.used OR u.reserved_bytes <> a.reserved);

ALTER TABLE space_artifacts DROP COLUMN IF EXISTS meta, DROP COLUMN IF EXISTS meta_epoch;
ALTER TABLE space_artifacts ADD COLUMN name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 255 AND name NOT IN ('.', '..')
    AND strpos(name, '/') = 0 AND strpos(name, E'\\') = 0);
ALTER TABLE space_artifacts ADD COLUMN mime text NOT NULL CHECK (char_length(mime) BETWEEN 3 AND 255);
ALTER TABLE space_artifacts ADD COLUMN path text NOT NULL DEFAULT '' CHECK (octet_length(path) <= 4096);
ALTER TABLE space_artifact_versions DROP COLUMN IF EXISTS epoch;

DROP TABLE IF EXISTS collab_sealed_updates, collab_sealed_snapshots;

DROP TABLE IF EXISTS project_memory;

DELETE FROM project_agent_messages;
ALTER TABLE project_agent_messages DROP COLUMN IF EXISTS epoch, DROP COLUMN IF EXISTS sealed;
ALTER TABLE project_agent_messages ADD COLUMN body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 8000);

-- +goose Down
SELECT 1;
