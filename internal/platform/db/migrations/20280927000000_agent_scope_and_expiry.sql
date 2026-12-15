-- +goose Up
SELECT set_config('app.rls_mode','service',true);

ALTER TABLE space_agent_environments ADD COLUMN automatic boolean NOT NULL DEFAULT false;
ALTER TABLE space_agent_requests
  ADD COLUMN expires_at timestamptz,
  ADD COLUMN attempted_at timestamptz;
UPDATE space_agent_requests SET expires_at=LEAST(created_at+interval '15 minutes',
    COALESCE(answered_at + interval '60 seconds','infinity'::timestamptz)),
    attempted_at=answered_at;
ALTER TABLE space_agent_requests
  ALTER COLUMN expires_at SET DEFAULT (clock_timestamp()+interval '15 minutes'),
  ALTER COLUMN expires_at SET NOT NULL;
CREATE INDEX agent_requests_expiring ON space_agent_requests(expires_at)
    WHERE state IN ('pending','answered');

-- +goose Down
-- Removing the deadline can reopen stale decisions.
SELECT 1;
