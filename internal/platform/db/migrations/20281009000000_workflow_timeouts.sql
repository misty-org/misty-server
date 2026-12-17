-- +goose Up
-- Queue wakeups need a capability bit without decrypting prompts or
-- exposing their duration. Existing entries keep their original semantics.
ALTER TABLE space_agent_queue ADD COLUMN workflow_timed boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT space_agent_queue_timed_host CHECK (NOT workflow_timed OR
    (target_pinned AND host_only AND target_device_id IS NOT NULL AND
     target_user_id = sender_user_id AND edited_at IS NULL AND edit_hold_id IS NULL));

-- +goose Down
-- Never silently convert an unclaimed or gated step to unlimited execution.
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT FROM space_agent_queue WHERE workflow_timed) OR EXISTS (
    SELECT FROM space_workflow_runs WHERE status='waiting_approval'
      AND jsonb_path_exists(steps_json, '$[*].timeout_ms')
  ) THEN
    RAISE EXCEPTION 'Resolve pending timed workflows before downgrading';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE space_agent_queue DROP CONSTRAINT space_agent_queue_timed_host, DROP COLUMN workflow_timed;
