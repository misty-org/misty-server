-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE device_sign_in_requests
  ADD COLUMN client text NOT NULL DEFAULT 'cli' CHECK (client IN ('cli', 'phone'));

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE device_sign_in_requests DROP COLUMN IF EXISTS client;
