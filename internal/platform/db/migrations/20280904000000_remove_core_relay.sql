-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS account_core_charges;
DROP TABLE IF EXISTS account_core_credits;
ALTER TABLE account_controls
  DROP COLUMN IF EXISTS core_models,
  DROP COLUMN IF EXISTS core_allowance_cents;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_controls
  ADD COLUMN IF NOT EXISTS core_allowance_cents bigint CHECK (core_allowance_cents IS NULL OR core_allowance_cents >= 0),
  ADD COLUMN IF NOT EXISTS core_models text CHECK (core_models IS NULL OR core_models IN ('free', 'full'));
