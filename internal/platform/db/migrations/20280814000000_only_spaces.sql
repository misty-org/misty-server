-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

DROP TRIGGER IF EXISTS users_personal_space ON users;
DROP FUNCTION IF EXISTS misty_user_personal_space();
DROP FUNCTION IF EXISTS misty_ensure_personal_space(text);
DROP TRIGGER IF EXISTS spaces_protect_default_delete ON spaces;
DROP TRIGGER IF EXISTS spaces_protect_default_update ON spaces;
DROP FUNCTION IF EXISTS misty_protect_default_space();
DROP INDEX IF EXISTS spaces_one_default_per_owner_idx;

INSERT INTO space_storage_usage(space_id)
SELECT s.id FROM spaces s WHERE s.kind = 'space'
ON CONFLICT (space_id) DO NOTHING;

INSERT INTO space_roles(space_id, name, position, permissions, is_default)
SELECT s.id, 'everyone', 0, ARRAY['messages.read', 'messages.write', 'attachments.upload', 'storage.view_own_usage', 'studio.view', 'ask.run', 'artifacts.write', 'agents.make']::text[], true
FROM spaces s
WHERE s.kind = 'space' AND NOT EXISTS (SELECT 1 FROM space_roles r WHERE r.space_id = s.id AND r.is_default);

INSERT INTO space_channel_categories(id, space_id, name, position, is_default)
SELECT 'space_category_' || gen_random_uuid()::text, s.id, 'Channels',
       COALESCE((SELECT min(k.position) - 1 FROM space_channel_categories k WHERE k.space_id = s.id), 0), true
FROM spaces s
WHERE s.kind = 'space' AND NOT EXISTS (SELECT 1 FROM space_channel_categories k WHERE k.space_id = s.id AND k.is_default);

UPDATE space_conversations c SET category_id = k.id
FROM space_channel_categories k
WHERE c.category_id IS NULL AND c.kind = 'standard' AND k.space_id = c.space_id AND k.is_default;

UPDATE space_invitations SET revoked_at = now()
WHERE revoked_at IS NULL AND consumed_at IS NULL
  AND space_id IN (SELECT id FROM spaces WHERE kind = 'direct');
DELETE FROM space_join_requests WHERE space_id IN (SELECT id FROM spaces WHERE kind = 'direct');
DELETE FROM space_members WHERE space_id IN (SELECT id FROM spaces WHERE kind = 'direct');
UPDATE spaces SET lifecycle_state = 'pending_deletion', deletion_requested_at = COALESCE(deletion_requested_at, now()),
    permanent_delete_after = now(), updated_at = now()
WHERE kind = 'direct' AND lifecycle_state IN ('active', 'pending_deletion');

CREATE TEMP TABLE only_spaces_dm_messages AS
SELECT m.id, m.space_id FROM space_messages m
JOIN space_conversations c ON c.id = m.conversation_id AND c.kind = 'dm';

CREATE TEMP TABLE only_spaces_dm_attachments AS
SELECT a.id, a.space_id, a.file_id, a.upload_id, COALESCE(c.logical_bytes, 0) AS bytes
FROM space_message_attachments a
JOIN only_spaces_dm_messages m ON m.id = a.message_id
LEFT JOIN space_storage_contributions c ON c.space_id = a.space_id AND c.source_kind = 'attachment'
    AND c.source_id = a.id AND c.state IN ('active', 'recovery');

DELETE FROM space_item_aliases i USING only_spaces_dm_attachments a
WHERE i.space_id = a.space_id AND i.target_kind = 'attachment' AND i.target_id = a.id;
UPDATE space_storage_contributions c SET state = 'released', released_at = now(), updated_at = now()
FROM only_spaces_dm_attachments a
WHERE c.space_id = a.space_id AND c.source_kind = 'attachment' AND c.source_id = a.id AND c.state IN ('active', 'recovery');
UPDATE space_message_attachments s SET lifecycle_state = 'deleted', deleted_at = now(), recover_until = NULL
FROM only_spaces_dm_attachments a WHERE s.id = a.id;
UPDATE space_library_uploads u SET state = 'deleted', version = version + 1, updated_at = now()
FROM only_spaces_dm_attachments a WHERE u.id = a.upload_id;
UPDATE library_files f SET lifecycle_state = 'deleted', deleted_at = now(), version = version + 1, updated_at = now()
WHERE f.id IN (SELECT file_id FROM only_spaces_dm_attachments)
  AND NOT EXISTS (SELECT 1 FROM space_message_attachments s WHERE s.file_id = f.id AND s.lifecycle_state IN ('ready', 'recovery'))
  AND NOT EXISTS (SELECT 1 FROM space_note_assets n WHERE n.file_id = f.id AND n.lifecycle_state IN ('ready', 'recovery'));
UPDATE library_blobs b SET lifecycle_state = 'deleted', deleted_at = now(), version = version + 1, updated_at = now()
WHERE b.id IN (SELECT f.blob_id FROM library_files f WHERE f.id IN (SELECT file_id FROM only_spaces_dm_attachments))
  AND NOT EXISTS (SELECT 1 FROM library_files f WHERE f.blob_id = b.id AND f.lifecycle_state <> 'deleted')
  AND NOT EXISTS (SELECT 1 FROM space_artifact_versions v WHERE v.blob_key = b.r2_object_key);
UPDATE space_storage_usage u SET used_bytes = GREATEST(0, u.used_bytes - gone.bytes), version = version + 1, updated_at = now()
FROM (SELECT space_id, sum(bytes) AS bytes FROM only_spaces_dm_attachments GROUP BY space_id) gone
WHERE u.space_id = gone.space_id AND gone.bytes > 0;
DELETE FROM space_events e USING only_spaces_dm_messages m WHERE e.entity_id = m.id;
DELETE FROM space_messages s USING only_spaces_dm_messages m WHERE s.id = m.id;
UPDATE space_library_uploads SET conversation_id = NULL
WHERE conversation_id IN (SELECT id FROM space_conversations WHERE kind = 'dm');
DELETE FROM space_conversations WHERE kind = 'dm';
DROP TABLE only_spaces_dm_attachments;
DROP TABLE only_spaces_dm_messages;

DROP TABLE IF EXISTS space_conversation_agents;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_dm_private;
ALTER TABLE space_conversations DROP CONSTRAINT IF EXISTS space_conversations_kind_check;
ALTER TABLE space_conversations ADD CONSTRAINT space_conversations_kind_check CHECK (kind = 'standard');

ALTER TABLE spaces DROP CONSTRAINT IF EXISTS spaces_direct_never_default;
DROP INDEX IF EXISTS spaces_direct_key_idx;
ALTER TABLE spaces DROP COLUMN direct_key, DROP COLUMN kind, DROP COLUMN is_default;

DROP TABLE IF EXISTS friendships, friend_request_sends, user_privacy, direct_migrations, call_keys;
ALTER TABLE account_controls DROP COLUMN IF EXISTS friend_requests_per_day;

DELETE FROM account_notices WHERE kind = 'personal_space_private';
ALTER TABLE account_notices DROP CONSTRAINT IF EXISTS account_notices_kind_check;
ALTER TABLE account_notices ADD CONSTRAINT account_notices_kind_check
    CHECK (kind ~ '^[a-z][a-z_]{0,63}$' AND kind <> 'personal_space_private');

-- +goose Down
SELECT 1;
