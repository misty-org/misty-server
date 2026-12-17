-- +goose Up
-- The queue normalizes the current device to a NULL target. Remember the
-- active prompt only for a verified local pin. Older pins remain unknown.
ALTER TABLE space_agent_queue ADD COLUMN local_steer_prompt_id text;

-- +goose Down
ALTER TABLE space_agent_queue DROP COLUMN local_steer_prompt_id;
