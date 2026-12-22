-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Stable per-installation server identity (single row).
CREATE TABLE IF NOT EXISTS server_installation_state (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  created_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO server_installation_state (singleton, server_id)
VALUES (true, 'srv_' || replace(gen_random_uuid()::text, '-', ''))
ON CONFLICT (singleton) DO NOTHING;

ALTER TABLE server_installation_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE server_installation_state FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS server_installation_state_service ON server_installation_state;
CREATE POLICY server_installation_state_service ON server_installation_state
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- Client-side enrolled device public keys for the encrypted personal vault.
-- Keys stay strictly client-side; revoking or removing a device sets revoked_at.
CREATE TABLE IF NOT EXISTS account_device_keys (
  device_id text PRIMARY KEY CHECK (char_length(device_id) BETWEEN 1 AND 128),
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  public_key_jwk jsonb NOT NULL,
  key_fingerprint text NOT NULL CHECK (char_length(key_fingerprint) BETWEEN 1 AND 256),
  enrolled_by_device_id text,
  enrolled_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz
);

CREATE INDEX IF NOT EXISTS account_device_keys_user_idx
  ON account_device_keys (user_id, device_id);

ALTER TABLE account_device_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_device_keys FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_device_keys_service ON account_device_keys;
CREATE POLICY account_device_keys_service ON account_device_keys
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- Client-side wrapped recovery bundle per account (plaintext key never leaves client).
CREATE TABLE IF NOT EXISTS account_recovery_bundles (
  user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  version int NOT NULL DEFAULT 1 CHECK (version >= 1),
  wrapped_key_ciphertext bytea NOT NULL,
  kdf_params jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE account_recovery_bundles ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_recovery_bundles FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_recovery_bundles_service ON account_recovery_bundles;
CREATE POLICY account_recovery_bundles_service ON account_recovery_bundles
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- End-to-end encrypted personal blobs (ciphertext + wrapped keys only).
CREATE TABLE IF NOT EXISTS encrypted_personal_blobs (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  server_id text NOT NULL CHECK (char_length(server_id) BETWEEN 1 AND 128),
  owner_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind text NOT NULL CHECK (kind IN ('message', 'checkpoint', 'memory', 'bot_thread', 'bot_instructions')),
  object_id text NOT NULL CHECK (char_length(object_id) BETWEEN 1 AND 256),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  aad_metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
  ciphertext bytea NOT NULL,
  wrapped_keys_json jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);

CREATE INDEX IF NOT EXISTS encrypted_personal_blobs_owner_kind_object_idx
  ON encrypted_personal_blobs (owner_user_id, kind, object_id);

CREATE INDEX IF NOT EXISTS encrypted_personal_blobs_owner_server_idx
  ON encrypted_personal_blobs (owner_user_id, server_id, updated_at DESC);

ALTER TABLE encrypted_personal_blobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE encrypted_personal_blobs FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS encrypted_personal_blobs_service ON encrypted_personal_blobs;
CREATE POLICY encrypted_personal_blobs_service ON encrypted_personal_blobs
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON server_installation_state TO misty_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON account_device_keys TO misty_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON account_recovery_bundles TO misty_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON encrypted_personal_blobs TO misty_app;
  END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS encrypted_personal_blobs;
DROP TABLE IF EXISTS account_recovery_bundles;
DROP TABLE IF EXISTS account_device_keys;
DROP TABLE IF EXISTS server_installation_state;
