-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Account-scoped Work metadata synced strictly across the user's own devices
-- (never shared with Space members, never storing secrets or local files).
CREATE TABLE user_work_sync (
  user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  workspaces jsonb NOT NULL DEFAULT '[]'::jsonb
    CHECK (jsonb_typeof(workspaces) = 'array' AND octet_length(workspaces::text) <= 131072),
  tabs jsonb NOT NULL DEFAULT '[]'::jsonb
    CHECK (jsonb_typeof(tabs) = 'array' AND octet_length(tabs::text) <= 131072),
  bots jsonb NOT NULL DEFAULT '[]'::jsonb
    CHECK (jsonb_typeof(bots) = 'array' AND octet_length(bots::text) <= 131072),
  updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE user_work_sync ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_work_sync FORCE ROW LEVEL SECURITY;
CREATE POLICY user_work_sync_service ON user_work_sync
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON user_work_sync TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS user_work_sync;
