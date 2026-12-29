-- +goose Up

ALTER TABLE public.space_task_comments
    ADD COLUMN actor_bot_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN actor_run_id text DEFAULT ''::text NOT NULL;

-- +goose Down

ALTER TABLE public.space_task_comments
    DROP COLUMN IF EXISTS actor_run_id,
    DROP COLUMN IF EXISTS actor_bot_id;
