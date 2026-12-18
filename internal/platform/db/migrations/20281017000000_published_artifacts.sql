-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Publicly published snapshots of Space HTML and Markdown artifacts, served
-- read-only from an isolated origin with a strict sandboxed CSP.
CREATE TABLE published_artifacts (
  slug text PRIMARY KEY CHECK (slug ~ '^[a-z0-9][a-z0-9-]{7,63}$'),
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  artifact_id text NOT NULL,
  version bigint NOT NULL CHECK (version >= 1),
  title text NOT NULL CHECK (octet_length(title) BETWEEN 1 AND 255),
  mime text NOT NULL CHECK (mime IN ('text/html', 'text/markdown')),
  published_by text NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz,
  FOREIGN KEY (space_id, artifact_id) REFERENCES space_artifacts(space_id, id) ON DELETE CASCADE,
  FOREIGN KEY (artifact_id, version) REFERENCES space_artifact_versions(artifact_id, version) ON DELETE CASCADE
);

CREATE INDEX published_artifacts_artifact_idx ON published_artifacts(space_id, artifact_id, created_at DESC);
CREATE INDEX published_artifacts_artifact_version_idx ON published_artifacts(artifact_id, version);
CREATE INDEX published_artifacts_published_by_idx ON published_artifacts(published_by);

ALTER TABLE published_artifacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE published_artifacts FORCE ROW LEVEL SECURITY;
CREATE POLICY published_artifacts_service ON published_artifacts
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON published_artifacts TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS published_artifacts;
