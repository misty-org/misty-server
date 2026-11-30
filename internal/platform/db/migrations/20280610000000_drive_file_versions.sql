-- +goose Up
-- Earlier versions of Space drive files. A save that replaces a file's content keeps what it
-- replaced here, pointing at the same content-addressed blob, so a version costs no bytes of its
-- own and counts against no storage limit. saved_by and saved_at are who saved that content and
-- when; replaced_at is when a later save replaced it, which is what the retention pass thins by:
-- everything for a day, the last of each hour to a week, the last of each day after that, and
-- nothing older than the Space's history_days (30 when its level sets none). A blob a version
-- still names is never retired. Purging an item drops its versions; purging a Space drops them
-- with its items.
SELECT set_config('app.rls_mode', 'service', true);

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

ALTER TABLE space_drive_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_drive_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_drive_versions_members ON space_drive_versions
  USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
  WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_drive_versions TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS space_drive_versions;
