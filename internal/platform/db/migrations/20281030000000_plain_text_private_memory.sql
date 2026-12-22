-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Private memory is readable text now. Old rows only pointed at opaque blobs, so they go with them.
DELETE FROM owner_memory_items;
ALTER TABLE owner_memory_items DROP COLUMN blob_id;
ALTER TABLE owner_memory_items
  ADD COLUMN title text NOT NULL CHECK (title <> ''),
  ADD COLUMN body text NOT NULL CHECK (body <> '');

DROP TABLE encrypted_personal_blobs;
DROP TABLE account_recovery_bundles;
DROP TABLE account_device_keys;

-- +goose Down
SELECT 1;
