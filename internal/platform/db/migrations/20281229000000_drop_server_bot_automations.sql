-- +goose Up

-- Bot schedules are now workflows in Automations on the Bot's own computer; the server no longer stores them.
DROP TABLE IF EXISTS public.owner_bot_automation_runs;
DROP TABLE IF EXISTS public.owner_bot_automations;

-- +goose Down

CREATE TABLE IF NOT EXISTS public.owner_bot_automations (
    id text PRIMARY KEY,
    owner_user_id text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    bot_id text NOT NULL REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    device_id text NOT NULL,
    name text NOT NULL,
    cron_expr text NOT NULL,
    timezone text NOT NULL DEFAULT 'UTC'::text,
    enabled boolean NOT NULL DEFAULT true,
    prompt text NOT NULL DEFAULT ''::text,
    script_text text NOT NULL DEFAULT ''::text,
    script_tools_json jsonb NOT NULL DEFAULT '[]'::jsonb,
    script_sha256 text NOT NULL DEFAULT ''::text,
    script_approved_sha256 text NOT NULL DEFAULT ''::text,
    script_approved_by_device_id text NOT NULL DEFAULT ''::text,
    script_approval_sig text NOT NULL DEFAULT ''::text,
    pending_script_text text NOT NULL DEFAULT ''::text,
    pending_script_sha256 text NOT NULL DEFAULT ''::text,
    pending_script_tools_json jsonb,
    time_limit_seconds integer NOT NULL DEFAULT 60,
    creator_kind text NOT NULL DEFAULT 'owner'::text,
    card_version bigint NOT NULL DEFAULT 1,
    last_claimed_time timestamp with time zone,
    next_run_at timestamp with time zone,
    late_after timestamp with time zone,
    late_notified_at timestamp with time zone,
    last_run_at timestamp with time zone,
    last_result text NOT NULL DEFAULT ''::text,
    consecutive_failures integer NOT NULL DEFAULT 0,
    watch_snapshot_hash text NOT NULL DEFAULT ''::text,
    watch_snapshot_text text NOT NULL DEFAULT ''::text,
    quiet_streak integer NOT NULL DEFAULT 0,
    carried jsonb NOT NULL DEFAULT '[]'::jsonb,
    deleted_by text NOT NULL DEFAULT ''::text,
    revision bigint NOT NULL DEFAULT 1,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    updated_at timestamp with time zone NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS public.owner_bot_automation_runs (
    id text PRIMARY KEY,
    owner_user_id text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    automation_id text NOT NULL REFERENCES public.owner_bot_automations(id) ON DELETE CASCADE,
    bot_id text NOT NULL,
    device_id text NOT NULL,
    scheduled_for timestamp with time zone NOT NULL,
    job_id text NOT NULL DEFAULT ''::text,
    state text NOT NULL,
    missed_count integer NOT NULL DEFAULT 0,
    stdout_excerpt text NOT NULL DEFAULT ''::text,
    error_text text NOT NULL DEFAULT ''::text,
    started_at timestamp with time zone NOT NULL DEFAULT now(),
    finished_at timestamp with time zone
);

ALTER TABLE public.owner_bot_automations ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_automations FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_automations_service ON public.owner_bot_automations
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_bot_automation_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_automation_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_automation_runs_service ON public.owner_bot_automation_runs
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
