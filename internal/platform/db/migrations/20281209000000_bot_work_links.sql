-- +goose Up

-- Which exchange a waiting message belongs to, so stopping the asker takes the message away with it.
ALTER TABLE public.owner_queued_messages
    ADD COLUMN exchange_id text DEFAULT ''::text NOT NULL;
UPDATE public.owner_queued_messages SET exchange_id = COALESCE(left(args::jsonb ->> 'exchange_id', 128), '')
    WHERE op IN ('bot.delegate', 'bot.answer') AND pg_input_is_valid(args, 'jsonb');
CREATE INDEX owner_queued_messages_exchange_idx ON public.owner_queued_messages USING btree (owner_user_id, exchange_id) WHERE (exchange_id <> ''::text);

CREATE INDEX owner_bot_exchanges_from_job_idx ON public.owner_bot_exchanges USING btree (from_job_id) WHERE (from_job_id <> ''::text);
CREATE INDEX owner_bot_exchanges_to_job_idx ON public.owner_bot_exchanges USING btree (to_job_id) WHERE (to_job_id <> ''::text);
CREATE INDEX owner_bot_exchanges_open_idx ON public.owner_bot_exchanges USING btree (expires_at)
    WHERE (state = ANY (ARRAY['pending_approval'::text, 'queued'::text, 'running'::text]));
CREATE INDEX owner_bot_jobs_parent_idx ON public.owner_bot_jobs USING btree (parent_job_id) WHERE (parent_job_id <> ''::text);

-- A Bot's edit waits with its tools, so approving it takes both. carried is what the run behind an automation had read,
-- and deleted_by says which agent deleted it. A person leaves both empty.
ALTER TABLE public.owner_bot_automations
    ADD COLUMN pending_script_tools_json jsonb,
    ADD COLUMN carried jsonb DEFAULT '[]'::jsonb NOT NULL,
    ADD COLUMN deleted_by text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_bot_automations_pending_tools_check CHECK (((pending_script_tools_json IS NULL) OR (jsonb_typeof(pending_script_tools_json) = 'array'::text))),
    ADD CONSTRAINT owner_bot_automations_carried_check CHECK ((jsonb_typeof(carried) = 'array'::text));
ALTER TABLE public.owner_pages ADD COLUMN trashed_by text DEFAULT ''::text NOT NULL;

-- "Run now" waits until the Bot's computer takes it, one for each automation. Until now it wrote a run nobody did.
UPDATE public.owner_bot_automation_runs SET state = 'skipped', error_text = 'It never started.', finished_at = now()
    WHERE state = 'running' AND started_at < now() - interval '1 day';
ALTER TABLE public.owner_bot_automation_runs
    DROP CONSTRAINT owner_bot_automation_runs_state_check,
    ADD CONSTRAINT owner_bot_automation_runs_state_check CHECK ((state = ANY (ARRAY['waiting'::text, 'running'::text, 'quiet'::text,
        'woke_bot'::text, 'completed'::text, 'failed'::text, 'skipped'::text])));
CREATE UNIQUE INDEX owner_bot_automation_runs_one_waiting_uidx ON public.owner_bot_automation_runs USING btree (automation_id) WHERE (state = 'waiting'::text);
CREATE INDEX owner_bot_automation_runs_open_idx ON public.owner_bot_automation_runs USING btree (started_at)
    WHERE (state = ANY (ARRAY['waiting'::text, 'running'::text]));

-- Old rows are let go by age.
CREATE INDEX owner_bot_questions_created_idx ON public.owner_bot_questions USING btree (created_at);
CREATE INDEX owner_bot_exchanges_created_idx ON public.owner_bot_exchanges USING btree (created_at);
CREATE INDEX owner_bot_automation_runs_started_idx ON public.owner_bot_automation_runs USING btree (started_at);
CREATE INDEX owner_bot_jobs_created_idx ON public.owner_bot_jobs USING btree (created_at);
CREATE INDEX owner_bot_audit_log_created_idx ON public.owner_bot_audit_log USING btree (created_at);
CREATE INDEX owner_bot_usage_daily_day_idx ON public.owner_bot_usage_daily USING btree (day_key);

-- +goose Down

DROP INDEX public.owner_bot_usage_daily_day_idx;
DROP INDEX public.owner_bot_audit_log_created_idx;
DROP INDEX public.owner_bot_jobs_created_idx;
DROP INDEX public.owner_bot_automation_runs_started_idx;
DROP INDEX public.owner_bot_exchanges_created_idx;
DROP INDEX public.owner_bot_questions_created_idx;

DROP INDEX public.owner_bot_automation_runs_open_idx;
DROP INDEX public.owner_bot_automation_runs_one_waiting_uidx;
DELETE FROM public.owner_bot_automation_runs WHERE state = 'waiting';
ALTER TABLE public.owner_bot_automation_runs
    DROP CONSTRAINT owner_bot_automation_runs_state_check,
    ADD CONSTRAINT owner_bot_automation_runs_state_check CHECK ((state = ANY (ARRAY['running'::text, 'quiet'::text, 'woke_bot'::text,
        'completed'::text, 'failed'::text, 'skipped'::text])));

ALTER TABLE public.owner_pages DROP COLUMN trashed_by;
ALTER TABLE public.owner_bot_automations
    DROP CONSTRAINT owner_bot_automations_carried_check,
    DROP CONSTRAINT owner_bot_automations_pending_tools_check,
    DROP COLUMN deleted_by,
    DROP COLUMN carried,
    DROP COLUMN pending_script_tools_json;

DROP INDEX public.owner_bot_jobs_parent_idx;
DROP INDEX public.owner_bot_exchanges_open_idx;
DROP INDEX public.owner_bot_exchanges_to_job_idx;
DROP INDEX public.owner_bot_exchanges_from_job_idx;
DROP INDEX public.owner_queued_messages_exchange_idx;
ALTER TABLE public.owner_queued_messages DROP COLUMN exchange_id;
