-- +goose Up

-- Milestones 4 & 5: Signed monotonically versioned Bot cards (removing dedicated home_device_id),
-- single-line Bot queue with heartbeat + unique taken lock, durable multi-turn Bot jobs,
-- capability-limited short-lived run passes, cross-device approval questions, daily limits,
-- private owner pages, per-Bot audit log, and owner-only Bot attribution columns.

ALTER TABLE public.owner_bots
    ADD COLUMN default_device_id text,
    ADD COLUMN usual_space_id text,
    ADD COLUMN permission_mode text DEFAULT 'ask'::text NOT NULL,
    ADD COLUMN daily_minutes_limit integer DEFAULT 120 NOT NULL,
    ADD COLUMN daily_usd_limit_cents integer DEFAULT 500 NOT NULL,
    ADD COLUMN card_version bigint DEFAULT 1 NOT NULL,
    ADD COLUMN card_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD COLUMN card_signature text DEFAULT ''::text NOT NULL,
    ADD COLUMN signed_by_device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN signed_at timestamp with time zone,
    ADD COLUMN requires_reconfirm boolean DEFAULT false NOT NULL,
    ADD COLUMN disabled_at timestamp with time zone,
    ADD CONSTRAINT owner_bots_default_device_check CHECK (((default_device_id IS NULL) OR (char_length(default_device_id) <= 128))),
    ADD CONSTRAINT owner_bots_permission_mode_check CHECK ((permission_mode = ANY (ARRAY['ask'::text, 'approved_ahead'::text, 'bypass'::text]))),
    ADD CONSTRAINT owner_bots_daily_minutes_check CHECK (((daily_minutes_limit >= 1) AND (daily_minutes_limit <= 1440))),
    ADD CONSTRAINT owner_bots_daily_usd_check CHECK (((daily_usd_limit_cents >= 0) AND (daily_usd_limit_cents <= 1000000))),
    ADD CONSTRAINT owner_bots_card_version_check CHECK ((card_version >= 1)),
    ADD CONSTRAINT owner_bots_card_json_check CHECK ((jsonb_typeof(card_json) = 'object'::text)),
    ADD CONSTRAINT owner_bots_card_sig_check CHECK ((octet_length(card_signature) <= 8192)),
    ADD CONSTRAINT owner_bots_usual_space_fkey FOREIGN KEY (usual_space_id) REFERENCES public.spaces(id) ON DELETE SET NULL;

UPDATE public.owner_bots SET default_device_id = NULLIF(home_device_id, '');

ALTER TABLE public.owner_bots
    DROP CONSTRAINT IF EXISTS owner_bots_home_device_id_check,
    DROP COLUMN home_device_id;

CREATE TABLE public.owner_bot_card_versions (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    card_version bigint NOT NULL,
    card_json jsonb NOT NULL,
    card_signature text DEFAULT ''::text NOT NULL,
    signed_by_device_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_card_versions_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_card_versions_bot_ver_uidx UNIQUE (bot_id, card_version),
    CONSTRAINT owner_bot_card_versions_ver_check CHECK ((card_version >= 1)),
    CONSTRAINT owner_bot_card_versions_json_check CHECK ((jsonb_typeof(card_json) = 'object'::text)),
    CONSTRAINT owner_bot_card_versions_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_card_versions_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_card_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_card_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_card_versions_service ON public.owner_bot_card_versions
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_card_versions_bot_idx ON public.owner_bot_card_versions USING btree (bot_id, card_version DESC);

-- Queue hardening: keep 'taken' state for entire job lifetime, add heartbeat & Bot-level unique taken lock.
ALTER TABLE public.owner_queued_messages
    ADD COLUMN bot_id text,
    ADD COLUMN last_sign_of_life timestamp with time zone,
    ADD COLUMN origin_kind text DEFAULT 'user'::text NOT NULL,
    ADD COLUMN origin_bot_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN card_version bigint DEFAULT 0 NOT NULL,
    ADD COLUMN interrupt_now boolean DEFAULT false NOT NULL,
    DROP CONSTRAINT owner_queued_messages_op_check,
    ADD CONSTRAINT owner_queued_messages_op_check CHECK ((op = ANY (ARRAY['conversation.message'::text, 'bot.message'::text, 'bot.job'::text, 'bot.automation'::text, 'bot.delegate'::text]))),
    ADD CONSTRAINT owner_queued_messages_origin_kind_check CHECK ((origin_kind = ANY (ARRAY['user'::text, 'automation'::text, 'bot'::text]))),
    ADD CONSTRAINT owner_queued_messages_bot_id_check CHECK (((bot_id IS NULL) OR (char_length(bot_id) <= 128)));

CREATE UNIQUE INDEX owner_queued_one_taken_per_bot_uidx
    ON public.owner_queued_messages USING btree (owner_user_id, bot_id)
    WHERE ((state = 'taken'::text) AND (bot_id IS NOT NULL));

CREATE INDEX owner_queued_messages_bot_order_idx
    ON public.owner_queued_messages USING btree (owner_user_id, bot_id, "position")
    WHERE (bot_id IS NOT NULL);

-- Turn provenance, device tracking, and parent linkage for offline branch splitting (M12).
ALTER TABLE public.owner_agent_turns
    ADD COLUMN device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN parent_turn_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN job_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN bot_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN taint_private boolean DEFAULT false NOT NULL,
    ADD COLUMN taint_outside boolean DEFAULT false NOT NULL,
    ADD COLUMN taint_sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    ADD COLUMN taint_signature text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_agent_turns_taint_sources_check CHECK ((jsonb_typeof(taint_sources) = 'array'::text));

CREATE INDEX owner_agent_turns_parent_idx ON public.owner_agent_turns USING btree (session_id, parent_turn_id) WHERE (parent_turn_id <> ''::text);

CREATE TABLE public.owner_bot_jobs (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    session_id text NOT NULL,
    device_id text NOT NULL,
    queue_entry_id text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'queued'::text NOT NULL,
    card_version bigint DEFAULT 1 NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    plan_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    done_when_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    report_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    recorded_facts_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    taint_private boolean DEFAULT false NOT NULL,
    taint_outside boolean DEFAULT false NOT NULL,
    taint_sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    working_seconds integer DEFAULT 0 NOT NULL,
    cost_cents integer DEFAULT 0 NOT NULL,
    stuck_turns integer DEFAULT 0 NOT NULL,
    parent_job_id text DEFAULT ''::text NOT NULL,
    origin_kind text DEFAULT 'user'::text NOT NULL,
    origin_bot_id text DEFAULT ''::text NOT NULL,
    stop_reason text DEFAULT ''::text NOT NULL,
    started_at timestamp with time zone,
    last_heartbeat_at timestamp with time zone,
    finished_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_jobs_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_jobs_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_bot_jobs_state_check CHECK ((state = ANY (ARRAY['queued'::text, 'running'::text, 'waiting'::text, 'completed'::text, 'interrupted'::text, 'stopped'::text, 'failed'::text, 'stuck'::text]))),
    CONSTRAINT owner_bot_jobs_origin_kind_check CHECK ((origin_kind = ANY (ARRAY['user'::text, 'automation'::text, 'bot'::text, 'mention'::text]))),
    CONSTRAINT owner_bot_jobs_plan_check CHECK ((jsonb_typeof(plan_json) = 'array'::text)),
    CONSTRAINT owner_bot_jobs_done_when_check CHECK ((jsonb_typeof(done_when_json) = 'array'::text)),
    CONSTRAINT owner_bot_jobs_report_check CHECK ((jsonb_typeof(report_json) = 'object'::text)),
    CONSTRAINT owner_bot_jobs_facts_check CHECK ((jsonb_typeof(recorded_facts_json) = 'array'::text)),
    CONSTRAINT owner_bot_jobs_taint_check CHECK ((jsonb_typeof(taint_sources) = 'array'::text)),
    CONSTRAINT owner_bot_jobs_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_jobs_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_jobs_service ON public.owner_bot_jobs
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_jobs_bot_idx ON public.owner_bot_jobs USING btree (owner_user_id, bot_id, created_at DESC);
CREATE INDEX owner_bot_jobs_active_idx ON public.owner_bot_jobs USING btree (owner_user_id, state, last_heartbeat_at) WHERE (state = ANY (ARRAY['running'::text, 'waiting'::text]));

CREATE TABLE public.owner_bot_run_passes (
    token_hash text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    job_id text NOT NULL,
    device_id text NOT NULL,
    capabilities jsonb DEFAULT '[]'::jsonb NOT NULL,
    allowed_space_ids text[] DEFAULT '{}'::text[] NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_run_passes_pkey PRIMARY KEY (token_hash),
    CONSTRAINT owner_bot_run_passes_caps_check CHECK ((jsonb_typeof(capabilities) = 'array'::text)),
    CONSTRAINT owner_bot_run_passes_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_run_passes_job_fkey FOREIGN KEY (job_id) REFERENCES public.owner_bot_jobs(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_run_passes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_run_passes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_run_passes FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_run_passes_service ON public.owner_bot_run_passes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_run_passes_job_idx ON public.owner_bot_run_passes USING btree (job_id) WHERE (revoked_at IS NULL);

CREATE TABLE public.owner_bot_questions (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    job_id text NOT NULL,
    action text NOT NULL,
    summary text NOT NULL,
    details_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    taint_sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    audience text DEFAULT ''::text NOT NULL,
    target_version bigint DEFAULT 0 NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    answered_by_device_id text DEFAULT ''::text NOT NULL,
    answer_signature text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    answered_at timestamp with time zone,
    CONSTRAINT owner_bot_questions_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_questions_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'allowed_once'::text, 'allowed_run'::text, 'allowed_always'::text, 'refused'::text, 'timed_out'::text, 'canceled'::text]))),
    CONSTRAINT owner_bot_questions_details_check CHECK ((jsonb_typeof(details_json) = 'object'::text)),
    CONSTRAINT owner_bot_questions_taint_check CHECK ((jsonb_typeof(taint_sources) = 'array'::text)),
    CONSTRAINT owner_bot_questions_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_questions_job_fkey FOREIGN KEY (job_id) REFERENCES public.owner_bot_jobs(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_questions_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_questions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_questions FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_questions_service ON public.owner_bot_questions
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_questions_owner_pending_idx ON public.owner_bot_questions USING btree (owner_user_id, state, created_at DESC);

CREATE TABLE public.owner_bot_usage_daily (
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    day_key text NOT NULL,
    working_seconds integer DEFAULT 0 NOT NULL,
    cost_cents integer DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_usage_daily_pkey PRIMARY KEY (owner_user_id, bot_id, day_key),
    CONSTRAINT owner_bot_usage_daily_day_check CHECK ((day_key ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'::text)),
    CONSTRAINT owner_bot_usage_daily_sec_check CHECK ((working_seconds >= 0)),
    CONSTRAINT owner_bot_usage_daily_cost_check CHECK ((cost_cents >= 0)),
    CONSTRAINT owner_bot_usage_daily_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_usage_daily_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_usage_daily ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_usage_daily FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_usage_daily_service ON public.owner_bot_usage_daily
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.owner_pages (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text DEFAULT ''::text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    title text NOT NULL,
    body text NOT NULL,
    sources_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    not_checked_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    origin text DEFAULT 'agent'::text NOT NULL,
    source_detail text DEFAULT ''::text NOT NULL,
    taint_private boolean DEFAULT false NOT NULL,
    taint_outside boolean DEFAULT false NOT NULL,
    published_artifact_id text DEFAULT ''::text NOT NULL,
    published_space_id text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    trashed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_pages_pkey PRIMARY KEY (id),
    CONSTRAINT owner_pages_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 256))),
    CONSTRAINT owner_pages_body_check CHECK ((octet_length(body) <= 262144)),
    CONSTRAINT owner_pages_sources_check CHECK ((jsonb_typeof(sources_json) = 'array'::text)),
    CONSTRAINT owner_pages_not_checked_check CHECK ((jsonb_typeof(not_checked_json) = 'array'::text)),
    CONSTRAINT owner_pages_origin_check CHECK ((origin = ANY (ARRAY['you'::text, 'agent'::text, 'website'::text, 'teammate'::text]))),
    CONSTRAINT owner_pages_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_pages_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_pages ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_pages FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_pages_service ON public.owner_pages
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_pages_owner_idx ON public.owner_pages USING btree (owner_user_id, trashed_at, updated_at DESC);

CREATE TABLE public.owner_bot_audit_log (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    device_id text DEFAULT ''::text NOT NULL,
    event_kind text NOT NULL,
    summary text NOT NULL,
    details_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_audit_log_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_audit_log_details_check CHECK ((jsonb_typeof(details_json) = 'object'::text)),
    CONSTRAINT owner_bot_audit_log_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_audit_log FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_audit_log_service ON public.owner_bot_audit_log
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_audit_log_bot_idx ON public.owner_bot_audit_log USING btree (owner_user_id, bot_id, created_at DESC);

-- Owner-only Bot attribution on Space task activity and artifact versions (never shown to teammates).
ALTER TABLE public.space_task_activity
    ADD COLUMN actor_bot_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN actor_run_id text DEFAULT ''::text NOT NULL;

ALTER TABLE public.space_artifact_versions
    ADD COLUMN actor_bot_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN actor_run_id text DEFAULT ''::text NOT NULL;

-- +goose Down

ALTER TABLE public.space_artifact_versions
    DROP COLUMN IF EXISTS actor_run_id,
    DROP COLUMN IF EXISTS actor_bot_id;

ALTER TABLE public.space_task_activity
    DROP COLUMN IF EXISTS actor_run_id,
    DROP COLUMN IF EXISTS actor_bot_id;

DROP TABLE IF EXISTS public.owner_bot_audit_log;
DROP TABLE IF EXISTS public.owner_pages;
DROP TABLE IF EXISTS public.owner_bot_usage_daily;
DROP TABLE IF EXISTS public.owner_bot_questions;
DROP TABLE IF EXISTS public.owner_bot_run_passes;
DROP TABLE IF EXISTS public.owner_bot_jobs;

DROP INDEX IF EXISTS public.owner_agent_turns_parent_idx;
ALTER TABLE public.owner_agent_turns
    DROP CONSTRAINT IF EXISTS owner_agent_turns_taint_sources_check,
    DROP COLUMN IF EXISTS taint_signature,
    DROP COLUMN IF EXISTS taint_sources,
    DROP COLUMN IF EXISTS taint_outside,
    DROP COLUMN IF EXISTS taint_private,
    DROP COLUMN IF EXISTS bot_id,
    DROP COLUMN IF EXISTS job_id,
    DROP COLUMN IF EXISTS parent_turn_id,
    DROP COLUMN IF EXISTS device_id;

DROP INDEX IF EXISTS public.owner_queued_messages_bot_order_idx;
DROP INDEX IF EXISTS public.owner_queued_one_taken_per_bot_uidx;
ALTER TABLE public.owner_queued_messages
    DROP CONSTRAINT IF EXISTS owner_queued_messages_bot_id_check,
    DROP CONSTRAINT IF EXISTS owner_queued_messages_origin_kind_check,
    DROP CONSTRAINT IF EXISTS owner_queued_messages_op_check,
    ADD CONSTRAINT owner_queued_messages_op_check CHECK ((op = ANY (ARRAY['conversation.message'::text, 'bot.message'::text]))),
    DROP COLUMN IF EXISTS interrupt_now,
    DROP COLUMN IF EXISTS card_version,
    DROP COLUMN IF EXISTS origin_bot_id,
    DROP COLUMN IF EXISTS origin_kind,
    DROP COLUMN IF EXISTS last_sign_of_life,
    DROP COLUMN IF EXISTS bot_id;

DROP TABLE IF EXISTS public.owner_bot_card_versions;

ALTER TABLE public.owner_bots
    ADD COLUMN home_device_id text DEFAULT ''::text NOT NULL;
UPDATE public.owner_bots SET home_device_id = COALESCE(default_device_id, 'legacy');
ALTER TABLE public.owner_bots
    ADD CONSTRAINT owner_bots_home_device_id_check CHECK (((char_length(home_device_id) >= 1) AND (char_length(home_device_id) <= 128))),
    DROP CONSTRAINT IF EXISTS owner_bots_usual_space_fkey,
    DROP CONSTRAINT IF EXISTS owner_bots_card_sig_check,
    DROP CONSTRAINT IF EXISTS owner_bots_card_json_check,
    DROP CONSTRAINT IF EXISTS owner_bots_card_version_check,
    DROP CONSTRAINT IF EXISTS owner_bots_daily_usd_check,
    DROP CONSTRAINT IF EXISTS owner_bots_daily_minutes_check,
    DROP CONSTRAINT IF EXISTS owner_bots_permission_mode_check,
    DROP CONSTRAINT IF EXISTS owner_bots_default_device_check,
    DROP COLUMN IF EXISTS disabled_at,
    DROP COLUMN IF EXISTS requires_reconfirm,
    DROP COLUMN IF EXISTS signed_at,
    DROP COLUMN IF EXISTS signed_by_device_id,
    DROP COLUMN IF EXISTS card_signature,
    DROP COLUMN IF EXISTS card_json,
    DROP COLUMN IF EXISTS card_version,
    DROP COLUMN IF EXISTS daily_usd_limit_cents,
    DROP COLUMN IF EXISTS daily_minutes_limit,
    DROP COLUMN IF EXISTS permission_mode,
    DROP COLUMN IF EXISTS usual_space_id,
    DROP COLUMN IF EXISTS default_device_id;
