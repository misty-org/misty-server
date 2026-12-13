-- +goose Up
-- Core v2: remove unused hidden Core channel (is_orchestrator), add message meta for reports/tasks,
-- add per-Space voice_id, and make Core off by default for new Spaces.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_orchestrators
  ALTER COLUMN conversation_id DROP NOT NULL,
  ALTER COLUMN agent_id SET DEFAULT '',
  ALTER COLUMN enabled SET DEFAULT false,
  ADD COLUMN IF NOT EXISTS voice_id text NOT NULL DEFAULT '';

UPDATE space_orchestrators SET conversation_id = NULL WHERE conversation_id IS NOT NULL;
DELETE FROM space_conversations WHERE is_orchestrator = TRUE;

ALTER TABLE space_core_messages
  ADD COLUMN IF NOT EXISTS meta jsonb;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_core_messages DROP COLUMN IF EXISTS meta;
ALTER TABLE space_orchestrators
  DROP COLUMN IF EXISTS voice_id,
  ALTER COLUMN enabled SET DEFAULT true;
