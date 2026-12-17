-- +goose Up
-- NULL identifies legacy integrations. An empty string is a private draft
-- awaiting an explicitly chosen computer and can never be enabled.
ALTER TABLE space_webhooks
  ADD COLUMN target_device_id TEXT,
  ADD COLUMN filters JSONB NOT NULL DEFAULT '[]',
  ADD COLUMN config_version UUID NOT NULL DEFAULT gen_random_uuid(),
  ADD CONSTRAINT private_trigger_host CHECK (NOT enabled OR target_device_id IS DISTINCT FROM '');

CREATE TABLE webhook_receipts (
  webhook_id TEXT NOT NULL REFERENCES space_webhooks(id) ON DELETE CASCADE,
  body_hash BYTEA NOT NULL,
  accepted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (webhook_id, body_hash)
);
CREATE INDEX webhook_receipts_time ON webhook_receipts(accepted_at);

-- +goose Down
-- Never convert a private trigger into an unrestricted legacy integration.
DELETE FROM space_webhooks WHERE target_device_id IS NOT NULL;
DROP TABLE webhook_receipts;
ALTER TABLE space_webhooks DROP CONSTRAINT private_trigger_host,
  DROP COLUMN target_device_id, DROP COLUMN filters, DROP COLUMN config_version;
