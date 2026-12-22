-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE owner_workflows
  ADD COLUMN IF NOT EXISTS payload_blob_id text NOT NULL DEFAULT '';

ALTER TABLE owner_workflow_runs
  ADD COLUMN IF NOT EXISTS result_blob_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS error_code text NOT NULL DEFAULT '';

ALTER TABLE owner_bot_delegations
  ADD COLUMN IF NOT EXISTS child_request_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS payload_blob_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS result_blob_id text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS error_code text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS pending_approvals_json jsonb NOT NULL DEFAULT '[]'::jsonb;

CREATE UNIQUE INDEX IF NOT EXISTS owner_bot_delegations_owner_bot_req_uidx
  ON owner_bot_delegations (owner_user_id, bot_id, child_request_id)
  WHERE child_request_id <> '';

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP INDEX IF EXISTS owner_bot_delegations_owner_bot_req_uidx;

ALTER TABLE owner_bot_delegations
  DROP COLUMN IF EXISTS pending_approvals_json,
  DROP COLUMN IF EXISTS error_code,
  DROP COLUMN IF EXISTS result_blob_id,
  DROP COLUMN IF EXISTS payload_blob_id,
  DROP COLUMN IF EXISTS child_request_id;

ALTER TABLE owner_workflow_runs
  DROP COLUMN IF EXISTS error_code,
  DROP COLUMN IF EXISTS result_blob_id;

ALTER TABLE owner_workflows
  DROP COLUMN IF EXISTS payload_blob_id;
