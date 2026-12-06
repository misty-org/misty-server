-- +goose Up
-- Project artifacts are sealed on the saving device with the Project's key (misty/docs/plans/projects-redesign.md,
-- D21). A version's bytes are ciphertext under an `MSA1` header carrying its epoch in the clear; the artifact's name,
-- kind and path travel inside one sealed descriptor (`meta`, under an `MSD1` header). The server keeps both, counts
-- the ciphertext's size against the Space's limits, refuses anything sealed under an epoch below the Project's
-- minimum, and derives nothing from the contents. Live file rooms over artifacts read plaintext, so they go.
-- It is a fresh start: every artifact, its versions, the uploads still in flight and the messages' references go, and
-- the blobs only artifacts used are retired, so the Library's orphan sweep deletes their objects.
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM space_upload_reservations WHERE upload_id IN (SELECT id FROM space_library_uploads WHERE purpose = 'artifact');
DELETE FROM space_library_uploads WHERE purpose = 'artifact' AND state <> 'ready';
DELETE FROM space_storage_contributions WHERE source_kind = 'artifact';

CREATE TEMP TABLE misty_artifact_retired_blobs (blob_key text PRIMARY KEY) ON COMMIT DROP;
INSERT INTO misty_artifact_retired_blobs SELECT DISTINCT blob_key FROM space_artifact_versions ON CONFLICT DO NOTHING;

DELETE FROM collab_rooms WHERE options ? 'file';
UPDATE space_messages SET artifact_ids = '{}'::text[] WHERE cardinality(artifact_ids) > 0;
DELETE FROM space_artifact_versions;
DELETE FROM space_artifacts;

WITH gone AS (
  UPDATE library_blobs b SET lifecycle_state = 'deleted', deleted_at = now(), version = b.version + 1, updated_at = now()
  FROM misty_artifact_retired_blobs r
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

ALTER TABLE space_artifacts DROP COLUMN name, DROP COLUMN mime, DROP COLUMN path;
ALTER TABLE space_artifacts ADD COLUMN meta bytea NOT NULL
  CHECK (octet_length(meta) BETWEEN 12 AND 65536 AND substring(meta FROM 1 FOR 4) = '\x4d534431'::bytea);
ALTER TABLE space_artifacts ADD COLUMN meta_epoch bigint NOT NULL CHECK (meta_epoch >= 0);
ALTER TABLE space_artifact_versions ADD COLUMN epoch bigint NOT NULL CHECK (epoch >= 0);

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DELETE FROM space_artifact_versions;
DELETE FROM space_artifacts;
ALTER TABLE space_artifact_versions DROP COLUMN IF EXISTS epoch;
ALTER TABLE space_artifacts DROP COLUMN IF EXISTS meta_epoch, DROP COLUMN IF EXISTS meta;
ALTER TABLE space_artifacts ADD COLUMN name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 255 AND name NOT IN ('.', '..')
    AND strpos(name, '/') = 0 AND strpos(name, E'\\') = 0);
ALTER TABLE space_artifacts ADD COLUMN mime text NOT NULL CHECK (char_length(mime) BETWEEN 3 AND 255);
ALTER TABLE space_artifacts ADD COLUMN path text NOT NULL DEFAULT '' CHECK (octet_length(path) <= 4096);
