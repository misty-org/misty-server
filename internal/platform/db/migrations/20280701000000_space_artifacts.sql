-- +goose Up
-- Artifacts: what a Space's agents make (images, video, audio, documents, designs, data, reports),
-- kept on the Space's server with every version. Each save is a new version numbered from 1;
-- current_version is the one the artifact shows, and restoring an earlier one only moves it there,
-- so later versions stay. last_version is the highest number ever given, so a deleted version's
-- number is never reused. revision counts changes to what the artifact holds (a save or a
-- restore), which live rooms check their saves against. agent_id, thread_id, project_id and path
-- say where it came from ('' when nothing). A version's bytes are the Library's content-addressed
-- blobs (library_blobs), stored once per security domain, and each version counts against the
-- storage limits through its own contribution (source_kind 'artifact', source_id '<id>#<version>')
-- until it is deleted. A message names the artifacts it carries in artifact_ids.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_artifacts (
  id text PRIMARY KEY CHECK (id ~ '^art_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 255 AND name NOT IN ('.', '..')
    AND strpos(name, '/') = 0 AND strpos(name, E'\\') = 0),
  mime text NOT NULL CHECK (char_length(mime) BETWEEN 3 AND 255),
  current_version bigint NOT NULL CHECK (current_version >= 1),
  last_version bigint NOT NULL CHECK (last_version >= current_version),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  agent_id text NOT NULL DEFAULT '' CHECK (octet_length(agent_id) <= 128),
  thread_id text NOT NULL DEFAULT '' CHECK (octet_length(thread_id) <= 128),
  project_id text NOT NULL DEFAULT '' CHECK (octet_length(project_id) <= 128),
  path text NOT NULL DEFAULT '' CHECK (octet_length(path) <= 4096),
  created_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  updated_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT space_artifacts_space_artifact_key UNIQUE (space_id, id)
);
CREATE INDEX space_artifacts_recent_idx ON space_artifacts(space_id, updated_at DESC, id DESC);
CREATE INDEX space_artifacts_agent_idx ON space_artifacts(space_id, agent_id, updated_at DESC) WHERE agent_id <> '';
CREATE INDEX space_artifacts_thread_idx ON space_artifacts(space_id, thread_id, updated_at DESC) WHERE thread_id <> '';
CREATE INDEX space_artifacts_project_idx ON space_artifacts(space_id, project_id, updated_at DESC) WHERE project_id <> '';
CREATE INDEX space_artifacts_created_by_idx ON space_artifacts(created_by);
CREATE INDEX space_artifacts_updated_by_idx ON space_artifacts(updated_by);

-- saved_by_thread_id is the thread whose run saved the version ('' for a person or a live room).
CREATE TABLE space_artifact_versions (
  artifact_id text NOT NULL,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  version bigint NOT NULL CHECK (version >= 1),
  sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  byte_size bigint NOT NULL CHECK (byte_size > 0),
  blob_key text NOT NULL REFERENCES library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT,
  saved_by_user_id text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  saved_by_agent_id text NOT NULL DEFAULT '' CHECK (octet_length(saved_by_agent_id) <= 128),
  saved_by_thread_id text NOT NULL DEFAULT '' CHECK (octet_length(saved_by_thread_id) <= 128),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (artifact_id, version),
  FOREIGN KEY (space_id, artifact_id) REFERENCES space_artifacts(space_id, id) ON DELETE CASCADE
);
CREATE INDEX space_artifact_versions_blob_idx ON space_artifact_versions(blob_key);
CREATE INDEX space_artifact_versions_space_idx ON space_artifact_versions(space_id);
CREATE INDEX space_artifact_versions_saved_by_idx ON space_artifact_versions(saved_by_user_id);

-- An artifact's bytes travel as Library uploads of their own purpose, bound only to the Space; a
-- large one goes up as a multipart upload where the object store offers that.
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_purpose_check;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_purpose_check
  CHECK (purpose IN ('library', 'attachment', 'note_attachment', 'drawing_attachment', 'deck_attachment', 'drive', 'artifact'));
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_multipart_ck;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_multipart_ck
  CHECK ((multipart_upload_id IS NULL OR purpose IN ('drive', 'artifact')) AND ((multipart_upload_id IS NULL) = (multipart_part_size IS NULL)));
CREATE INDEX space_library_uploads_artifact_idx ON space_library_uploads(space_id, user_id, client_sha256, requested_byte_size)
  WHERE purpose = 'artifact';

ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'drive', 'artifact'));

ALTER TABLE space_messages ADD COLUMN artifact_ids text[] NOT NULL DEFAULT '{}'::text[];

-- Every member saves artifacts (spaces.DefaultEveryonePermissions holds artifacts.write); deleting
-- someone else's artifact or versions takes artifacts.manage, which the roles that moderate a
-- Space's messages hold. The owner holds both without a role, and administrator brings both.
UPDATE space_roles SET permissions = array_append(permissions, 'artifacts.write'), updated_at = now()
WHERE is_default AND NOT ('artifacts.write' = ANY(permissions));
UPDATE space_roles SET permissions = array_append(permissions, 'artifacts.manage'), updated_at = now()
WHERE NOT is_default AND 'messages.manage' = ANY(permissions) AND NOT ('artifacts.manage' = ANY(permissions));

-- Every member reads a Space's artifacts. The API reaches them as the service, which checks
-- membership and permissions itself.
ALTER TABLE space_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_artifacts FORCE ROW LEVEL SECURITY;
CREATE POLICY space_artifacts_members ON space_artifacts
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));
ALTER TABLE space_artifact_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_artifact_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_artifact_versions_members ON space_artifact_versions
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_artifacts, space_artifact_versions TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

UPDATE space_roles SET permissions = array_remove(array_remove(permissions, 'artifacts.write'), 'artifacts.manage'), updated_at = now()
WHERE 'artifacts.write' = ANY(permissions) OR 'artifacts.manage' = ANY(permissions);

ALTER TABLE space_messages DROP COLUMN IF EXISTS artifact_ids;

WITH released AS (
  UPDATE space_storage_contributions SET state = 'released', released_at = now(), updated_at = now()
  WHERE source_kind = 'artifact' AND state IN ('active', 'recovery')
  RETURNING space_id, logical_bytes
)
UPDATE space_storage_usage u SET used_bytes = GREATEST(0, u.used_bytes - r.bytes), version = u.version + 1, updated_at = now()
FROM (SELECT space_id, sum(logical_bytes) AS bytes FROM released GROUP BY space_id) r
WHERE u.space_id = r.space_id;
DELETE FROM space_storage_contributions WHERE source_kind = 'artifact';
ALTER TABLE space_storage_contributions DROP CONSTRAINT space_storage_contributions_source_kind_check;
ALTER TABLE space_storage_contributions ADD CONSTRAINT space_storage_contributions_source_kind_check
  CHECK (source_kind IN ('attachment', 'library_item', 'import', 'duplicate', 'edit', 'export',
    'note_asset', 'drawing_asset', 'deck_asset', 'item_content', 'drive'));

DELETE FROM space_upload_reservations WHERE upload_id IN (SELECT id FROM space_library_uploads WHERE purpose = 'artifact');
DELETE FROM space_library_uploads WHERE purpose = 'artifact';
DROP INDEX IF EXISTS space_library_uploads_artifact_idx;
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_multipart_ck;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_multipart_ck
  CHECK ((multipart_upload_id IS NULL OR purpose = 'drive') AND ((multipart_upload_id IS NULL) = (multipart_part_size IS NULL)));
ALTER TABLE space_library_uploads DROP CONSTRAINT space_library_uploads_purpose_check;
ALTER TABLE space_library_uploads ADD CONSTRAINT space_library_uploads_purpose_check
  CHECK (purpose IN ('library', 'attachment', 'note_attachment', 'drawing_attachment', 'deck_attachment', 'drive'));

DROP TABLE IF EXISTS space_artifact_versions;
DROP TABLE IF EXISTS space_artifacts;
