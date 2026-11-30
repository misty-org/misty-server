-- +goose Up
-- The Space drive goes: what agents make is kept as artifacts, and work done together lives in
-- GitHub. Its files, earlier versions, open marks and live rooms go with it, and their bytes stop
-- counting: drive uploads still in flight give their reservations back, every drive contribution
-- goes, and the blobs only the drive used are retired, so the Library's orphan sweep deletes their
-- objects. A message's file_node_ids go too (messages carry artifact_ids), and roles lose the
-- drive's permissions. There are no real users yet, so nothing moves into artifacts.
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM space_upload_reservations WHERE upload_id IN (SELECT id FROM space_library_uploads WHERE purpose = 'drive');
DELETE FROM space_library_uploads WHERE purpose = 'drive';
DELETE FROM space_storage_contributions WHERE source_kind = 'drive';

CREATE TEMP TABLE misty_drive_retired_blobs (blob_key text PRIMARY KEY) ON COMMIT DROP;
INSERT INTO misty_drive_retired_blobs
  SELECT blob_key FROM space_drive_items WHERE blob_key IS NOT NULL
  UNION
  SELECT blob_key FROM space_drive_versions
ON CONFLICT DO NOTHING;

DELETE FROM collab_rooms WHERE options ? 'file';

DROP TABLE space_drive_versions;
DROP TABLE space_drive_in_use;
DROP TABLE space_drive_items;
DROP TABLE space_drives;
DROP FUNCTION IF EXISTS misty_drive_name_fold(text);

WITH gone AS (
  UPDATE library_blobs b SET lifecycle_state = 'deleted', deleted_at = now(), version = b.version + 1, updated_at = now()
  FROM misty_drive_retired_blobs r
  WHERE b.r2_object_key = r.blob_key AND b.lifecycle_state = 'ready'
    AND NOT EXISTS (SELECT 1 FROM library_legal_holds h WHERE h.active AND h.target_kind = 'blob' AND h.target_id = b.id)
    AND NOT EXISTS (SELECT 1 FROM library_files f WHERE f.blob_id = b.id AND f.lifecycle_state NOT IN ('purging', 'deleted'))
    AND NOT EXISTS (SELECT 1 FROM library_derivatives d WHERE d.derivative_blob_id = b.id AND d.lifecycle_state <> 'deleted')
    AND NOT EXISTS (SELECT 1 FROM library_exports e WHERE e.export_blob_id = b.id AND e.state <> 'deleted')
    AND NOT EXISTS (SELECT 1 FROM space_artifact_versions av WHERE av.blob_key = b.r2_object_key)
  RETURNING b.r2_object_key
)
UPDATE space_library_uploads u SET state = 'deleted', version = u.version + 1, updated_at = now()
FROM gone WHERE u.object_key = gone.r2_object_key AND u.state = 'ready';

DROP INDEX IF EXISTS space_library_uploads_drive_idx;
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_multipart_ck;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_multipart_ck
  CHECK ((multipart_upload_id IS NULL OR purpose = 'artifact') AND ((multipart_upload_id IS NULL) = (multipart_part_size IS NULL)));
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_purpose_check;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_purpose_check
  CHECK (purpose IN ('library', 'attachment', 'note_attachment', 'drawing_attachment', 'deck_attachment', 'artifact'));
ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'artifact'));
ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_state_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_state_check
  CHECK (state IN ('active', 'recovery', 'released'));

ALTER TABLE space_messages DROP COLUMN file_node_ids;

UPDATE space_roles SET permissions = ARRAY(
    SELECT p FROM unnest(permissions) WITH ORDINALITY AS t(p, n)
    WHERE p NOT IN ('drive.write', 'drive.purge')
    ORDER BY n),
  updated_at = now()
WHERE permissions && ARRAY['drive.write', 'drive.purge']::text[];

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

-- +goose Down
-- The drive's schema comes back empty; its files, versions and messages' file references are not
-- restored, and roles don't get its permissions back.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_messages ADD COLUMN file_node_ids text[] NOT NULL DEFAULT '{}'::text[];

ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_state_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_state_check
  CHECK (state IN ('active', 'recovery', 'released', 'trashed'));
ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'drive', 'artifact'));
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_purpose_check;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_purpose_check
  CHECK (purpose IN ('library', 'attachment', 'note_attachment', 'drawing_attachment', 'deck_attachment', 'drive', 'artifact'));
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_multipart_ck;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_multipart_ck
  CHECK ((multipart_upload_id IS NULL OR purpose IN ('drive', 'artifact')) AND ((multipart_upload_id IS NULL) = (multipart_part_size IS NULL)));
CREATE INDEX space_library_uploads_drive_idx ON space_library_uploads(space_id, user_id, client_sha256, requested_byte_size)
  WHERE purpose = 'drive';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_drive_name_fold(name text) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
  SELECT replace(replace(replace(replace(replace(replace(replace(replace(replace(
    lower(normalize(name, NFD)),
    'ß', 'ss'), 'ς', 'σ'), 'ﬀ', 'ff'), 'ﬁ', 'fi'), 'ﬂ', 'fl'), 'ﬃ', 'ffi'), 'ﬄ', 'ffl'),
    'ﬅ', 'st'), 'ﬆ', 'st')
$$;
-- +goose StatementEnd

CREATE TABLE space_drives (
  space_id text PRIMARY KEY REFERENCES spaces(id) ON DELETE CASCADE,
  drive_seq bigint NOT NULL DEFAULT 0 CHECK (drive_seq >= 0),
  drive_tombstone_horizon bigint NOT NULL DEFAULT 0 CHECK (drive_tombstone_horizon >= 0),
  CHECK (drive_tombstone_horizon <= drive_seq)
);

CREATE TABLE space_drive_items (
  id text PRIMARY KEY CHECK (id ~ '^drv_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  parent_id text,
  name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 255 AND name NOT IN ('.', '..')
    AND strpos(name, '/') = 0 AND strpos(name, E'\\') = 0),
  kind text NOT NULL CHECK (kind IN ('file', 'folder')),
  sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  byte_size bigint NOT NULL DEFAULT 0 CHECK (byte_size >= 0),
  mtime_ms bigint NOT NULL DEFAULT 0,
  blob_key text REFERENCES library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT,
  version bigint NOT NULL DEFAULT 1 CHECK (version >= 1),
  seq bigint NOT NULL CHECK (seq >= 1),
  modified_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  modified_at timestamptz NOT NULL DEFAULT now(),
  created_at timestamptz NOT NULL DEFAULT now(),
  trashed_at timestamptz,
  trashed_by text REFERENCES users(id) ON DELETE RESTRICT,
  deleted_at timestamptz,
  replaced_of text REFERENCES space_drive_items(id) ON DELETE SET NULL,
  content_version bigint NOT NULL DEFAULT 1,
  trashed_from text,
  trashed_name text,
  CONSTRAINT space_drive_items_space_item_key UNIQUE (space_id, id),
  CONSTRAINT space_drive_items_seq_key UNIQUE (space_id, seq),
  FOREIGN KEY (space_id, parent_id) REFERENCES space_drive_items(space_id, id),
  CHECK (parent_id IS NULL OR parent_id <> id),
  CHECK ((kind = 'file') = (sha256 IS NOT NULL)),
  CHECK (kind = 'file' OR (byte_size = 0 AND blob_key IS NULL AND mtime_ms = 0)),
  CHECK (deleted_at IS NOT NULL OR kind = 'folder' OR ((byte_size = 0) = (blob_key IS NULL))),
  CHECK (deleted_at IS NULL OR (blob_key IS NULL AND parent_id IS NULL)),
  CHECK ((trashed_at IS NULL) = (trashed_by IS NULL)),
  CONSTRAINT space_drive_items_replaced_of_ck CHECK (replaced_of IS NULL OR replaced_of <> id),
  CONSTRAINT space_drive_items_content_version_ck CHECK (content_version >= 1 AND content_version <= version),
  CONSTRAINT space_drive_items_trashed_from_ck CHECK (trashed_at IS NOT NULL OR (trashed_from IS NULL AND trashed_name IS NULL))
);
CREATE UNIQUE INDEX space_drive_items_name_idx ON space_drive_items(space_id, COALESCE(parent_id, ''), lower(name))
  WHERE deleted_at IS NULL;
CREATE INDEX space_drive_items_name_fold_idx
  ON space_drive_items(space_id, COALESCE(parent_id, ''), misty_drive_name_fold(name))
  WHERE deleted_at IS NULL;
CREATE INDEX space_drive_items_parent_idx ON space_drive_items(parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX space_drive_items_blob_idx ON space_drive_items(blob_key) WHERE blob_key IS NOT NULL;
CREATE INDEX space_drive_items_trash_expiry_idx ON space_drive_items(trashed_at)
  WHERE trashed_at IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX space_drive_items_tombstone_idx ON space_drive_items(deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX space_drive_items_modified_by_idx ON space_drive_items(modified_by);
CREATE INDEX space_drive_items_trashed_by_idx ON space_drive_items(trashed_by) WHERE trashed_by IS NOT NULL;
CREATE INDEX space_drive_items_replaced_of_idx ON space_drive_items(replaced_of) WHERE replaced_of IS NOT NULL;

CREATE TABLE space_drive_in_use (
  item_id text NOT NULL REFERENCES space_drive_items(id) ON DELETE CASCADE,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id text NOT NULL CHECK (device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  device_name text NOT NULL CHECK (char_length(device_name) BETWEEN 1 AND 64),
  editing boolean NOT NULL DEFAULT false,
  expires_at timestamptz NOT NULL,
  handover_until timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  connection_held boolean NOT NULL DEFAULT false,
  held_by integer,
  PRIMARY KEY (item_id, user_id, device_id)
);
CREATE UNIQUE INDEX space_drive_in_use_editor_idx ON space_drive_in_use(item_id, user_id) WHERE editing;
CREATE INDEX space_drive_in_use_expiry_idx ON space_drive_in_use(expires_at);
CREATE INDEX space_drive_in_use_user_idx ON space_drive_in_use(user_id);

CREATE TABLE space_drive_versions (
  item_id text NOT NULL,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  content_version bigint NOT NULL CHECK (content_version >= 1),
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  byte_size bigint NOT NULL CHECK (byte_size > 0),
  blob_key text NOT NULL REFERENCES library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT,
  saved_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  saved_at timestamptz NOT NULL,
  replaced_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (item_id, content_version),
  FOREIGN KEY (space_id, item_id) REFERENCES space_drive_items(space_id, id) ON DELETE CASCADE
);
CREATE INDEX space_drive_versions_blob_idx ON space_drive_versions(blob_key);
CREATE INDEX space_drive_versions_space_idx ON space_drive_versions(space_id);
CREATE INDEX space_drive_versions_saved_by_idx ON space_drive_versions(saved_by);

ALTER TABLE space_drives ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_drives FORCE ROW LEVEL SECURITY;
CREATE POLICY space_drives_members ON space_drives
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));
ALTER TABLE space_drive_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_drive_items FORCE ROW LEVEL SECURITY;
CREATE POLICY space_drive_items_members ON space_drive_items
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));
ALTER TABLE space_drive_in_use ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_drive_in_use FORCE ROW LEVEL SECURITY;
CREATE POLICY space_drive_in_use_members ON space_drive_in_use
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));
ALTER TABLE space_drive_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_drive_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_drive_versions_members ON space_drive_versions
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_drives, space_drive_items, space_drive_in_use, space_drive_versions TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd
