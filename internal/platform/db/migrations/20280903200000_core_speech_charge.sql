-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_core_charges DROP CONSTRAINT IF EXISTS account_core_charges_kind_check;
ALTER TABLE account_core_charges ADD CONSTRAINT account_core_charges_kind_check
  CHECK (kind IN ('chat', 'transcription', 'speech'));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_core_charges DROP CONSTRAINT IF EXISTS account_core_charges_kind_check;
ALTER TABLE account_core_charges ADD CONSTRAINT account_core_charges_kind_check
  CHECK (kind IN ('chat', 'transcription'));
