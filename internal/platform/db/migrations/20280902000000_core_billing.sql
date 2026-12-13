-- +goose Up
-- Core, the hosted models a person reaches through the server's own OpenRouter and ElevenLabs keys, is metered per
-- account. core_allowance_cents is the dollars of Core included each usage period, in US cents; core_models 'free'
-- keeps an account on OpenRouter's free models. NULL is unlimited and 'full', so a self-hosted server's accounts
-- behave as before. A top-up (account_core_credits) is added once per id and never expires. Each charge is recorded
-- once under its key and split as it is made: first from what is left of the period's allowance, the rest from
-- credit. The credit balance is every top-up less every charge taken from credit; it may fall below zero by one call.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_controls
  ADD COLUMN IF NOT EXISTS core_allowance_cents bigint CHECK (core_allowance_cents IS NULL OR core_allowance_cents >= 0),
  ADD COLUMN IF NOT EXISTS core_models text CHECK (core_models IS NULL OR core_models IN ('free', 'full'));

CREATE TABLE IF NOT EXISTS account_core_credits (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  id text NOT NULL CHECK (char_length(id) BETWEEN 1 AND 128),
  cents bigint NOT NULL CHECK (cents > 0),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, id)
);

CREATE TABLE IF NOT EXISTS account_core_charges (
  user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  key text NOT NULL CHECK (char_length(key) BETWEEN 1 AND 200),
  kind text NOT NULL CHECK (kind IN ('chat', 'transcription')),
  cents bigint NOT NULL CHECK (cents > 0),
  from_allowance bigint NOT NULL CHECK (from_allowance >= 0),
  from_credit bigint NOT NULL CHECK (from_credit >= 0),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, key),
  CONSTRAINT account_core_charges_split CHECK (from_allowance + from_credit = cents)
);
CREATE INDEX IF NOT EXISTS account_core_charges_period_idx ON account_core_charges(user_id, created_at);

ALTER TABLE account_core_credits ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_core_credits FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_core_credits_access ON account_core_credits;
CREATE POLICY account_core_credits_access ON account_core_credits
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service());

ALTER TABLE account_core_charges ENABLE ROW LEVEL SECURITY;
ALTER TABLE account_core_charges FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS account_core_charges_access ON account_core_charges;
CREATE POLICY account_core_charges_access ON account_core_charges
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id())
  WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON account_core_credits, account_core_charges TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS account_core_charges;
DROP TABLE IF EXISTS account_core_credits;
ALTER TABLE account_controls
  DROP COLUMN IF EXISTS core_models,
  DROP COLUMN IF EXISTS core_allowance_cents;
