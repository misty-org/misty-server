-- +goose Up

-- Milestones 7, 9, 11 & 14: Private Misty Calendar (settings, events/due_items/work_sessions,
-- changes/suggestions/undo), Server-synced Bot Automations (cron + prompt/script + single-claim
-- last_claimed_time + 5-failure auto-disable), Bot-to-Bot Exchanges, and Owner-only Bot Group Chats.

CREATE TABLE public.owner_calendar_settings (
    owner_user_id text NOT NULL,
    timezone text DEFAULT 'UTC'::text NOT NULL,
    usable_hours_json jsonb DEFAULT '[{"day":1,"start":"09:00","end":"18:00"},{"day":2,"start":"09:00","end":"18:00"},{"day":3,"start":"09:00","end":"18:00"},{"day":4,"start":"09:00","end":"18:00"},{"day":5,"start":"09:00","end":"18:00"}]'::jsonb NOT NULL,
    max_session_minutes integer DEFAULT 90 NOT NULL,
    reminder_minutes_before integer DEFAULT 15 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_calendar_settings_pkey PRIMARY KEY (owner_user_id),
    CONSTRAINT owner_calendar_settings_tz_check CHECK (((char_length(timezone) >= 1) AND (char_length(timezone) <= 64))),
    CONSTRAINT owner_calendar_settings_hours_check CHECK ((jsonb_typeof(usable_hours_json) = 'array'::text)),
    CONSTRAINT owner_calendar_settings_max_sess_check CHECK (((max_session_minutes >= 15) AND (max_session_minutes <= 480))),
    CONSTRAINT owner_calendar_settings_rem_check CHECK (((reminder_minutes_before >= 0) AND (reminder_minutes_before <= 1440))),
    CONSTRAINT owner_calendar_settings_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_calendar_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_calendar_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_calendar_settings_service ON public.owner_calendar_settings
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.owner_calendar_events (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    kind text NOT NULL,
    title text NOT NULL,
    start_at timestamp with time zone,
    end_at timestamp with time zone,
    due_at timestamp with time zone,
    all_day boolean DEFAULT false NOT NULL,
    recurrence_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    link text DEFAULT ''::text NOT NULL,
    source_site text DEFAULT ''::text NOT NULL,
    source_id text DEFAULT ''::text NOT NULL,
    linked_due_id text DEFAULT ''::text NOT NULL,
    linked_task_id text DEFAULT ''::text NOT NULL,
    attached_page_id text DEFAULT ''::text NOT NULL,
    estimated_minutes integer DEFAULT 0 NOT NULL,
    done_at timestamp with time zone,
    note text DEFAULT ''::text NOT NULL,
    moved_note text DEFAULT ''::text NOT NULL,
    unscheduled_reason text DEFAULT ''::text NOT NULL,
    created_by_kind text DEFAULT 'owner'::text NOT NULL,
    created_by_bot_id text DEFAULT ''::text NOT NULL,
    owner_touched_at timestamp with time zone,
    last_changed_by text DEFAULT ''::text NOT NULL,
    reminder_sent_at timestamp with time zone,
    revision bigint DEFAULT 1 NOT NULL,
    trashed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_calendar_events_pkey PRIMARY KEY (id),
    CONSTRAINT owner_calendar_events_kind_check CHECK ((kind = ANY (ARRAY['event'::text, 'due_item'::text, 'work_session'::text]))),
    CONSTRAINT owner_calendar_events_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 256))),
    CONSTRAINT owner_calendar_events_recurrence_check CHECK ((jsonb_typeof(recurrence_json) = 'object'::text)),
    CONSTRAINT owner_calendar_events_est_check CHECK (((estimated_minutes >= 0) AND (estimated_minutes <= 10080))),
    CONSTRAINT owner_calendar_events_creator_check CHECK ((created_by_kind = ANY (ARRAY['owner'::text, 'bot'::text]))),
    CONSTRAINT owner_calendar_events_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_calendar_events_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_calendar_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_calendar_events FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_calendar_events_service ON public.owner_calendar_events
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_calendar_events_owner_range_idx ON public.owner_calendar_events USING btree (owner_user_id, start_at, end_at) WHERE (trashed_at IS NULL);
CREATE INDEX owner_calendar_events_due_idx ON public.owner_calendar_events USING btree (owner_user_id, due_at) WHERE ((trashed_at IS NULL) AND (due_at IS NOT NULL));
CREATE INDEX owner_calendar_events_reminder_idx ON public.owner_calendar_events USING btree (start_at) WHERE ((trashed_at IS NULL) AND (done_at IS NULL) AND (reminder_sent_at IS NULL) AND (start_at IS NOT NULL));

CREATE TABLE public.owner_calendar_changes (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    actor_kind text NOT NULL,
    actor_bot_id text DEFAULT ''::text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    before_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    after_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    state text DEFAULT 'applied'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    CONSTRAINT owner_calendar_changes_pkey PRIMARY KEY (id),
    CONSTRAINT owner_calendar_changes_actor_check CHECK ((actor_kind = ANY (ARRAY['owner'::text, 'bot'::text, 'server'::text]))),
    CONSTRAINT owner_calendar_changes_before_check CHECK ((jsonb_typeof(before_json) = 'array'::text)),
    CONSTRAINT owner_calendar_changes_after_check CHECK ((jsonb_typeof(after_json) = 'array'::text)),
    CONSTRAINT owner_calendar_changes_state_check CHECK ((state = ANY (ARRAY['applied'::text, 'suggested'::text, 'accepted'::text, 'declined'::text, 'undone'::text]))),
    CONSTRAINT owner_calendar_changes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_calendar_changes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_calendar_changes FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_calendar_changes_service ON public.owner_calendar_changes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_calendar_changes_owner_idx ON public.owner_calendar_changes USING btree (owner_user_id, created_at DESC);

CREATE TABLE public.owner_bot_automations (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    device_id text NOT NULL,
    name text NOT NULL,
    cron_expr text NOT NULL,
    timezone text DEFAULT 'UTC'::text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    prompt text DEFAULT ''::text NOT NULL,
    script_text text DEFAULT ''::text NOT NULL,
    script_tools_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    script_sha256 text DEFAULT ''::text NOT NULL,
    script_approved_sha256 text DEFAULT ''::text NOT NULL,
    script_approved_by_device_id text DEFAULT ''::text NOT NULL,
    script_approval_sig text DEFAULT ''::text NOT NULL,
    pending_script_text text DEFAULT ''::text NOT NULL,
    pending_script_sha256 text DEFAULT ''::text NOT NULL,
    time_limit_seconds integer DEFAULT 3600 NOT NULL,
    creator_kind text DEFAULT 'owner'::text NOT NULL,
    card_version bigint DEFAULT 1 NOT NULL,
    last_claimed_time timestamp with time zone,
    next_run_at timestamp with time zone,
    late_after timestamp with time zone,
    late_notified_at timestamp with time zone,
    last_run_at timestamp with time zone,
    last_result text DEFAULT ''::text NOT NULL,
    consecutive_failures integer DEFAULT 0 NOT NULL,
    watch_snapshot_hash text DEFAULT ''::text NOT NULL,
    watch_snapshot_text text DEFAULT ''::text NOT NULL,
    quiet_streak integer DEFAULT 0 NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_automations_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_automations_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 200))),
    CONSTRAINT owner_bot_automations_cron_check CHECK (((char_length(cron_expr) >= 5) AND (char_length(cron_expr) <= 128))),
    CONSTRAINT owner_bot_automations_body_check CHECK (((prompt <> ''::text) OR (script_text <> ''::text))),
    CONSTRAINT owner_bot_automations_script_size_check CHECK ((octet_length(script_text) <= 32768)),
    CONSTRAINT owner_bot_automations_pending_size_check CHECK ((octet_length(pending_script_text) <= 32768)),
    CONSTRAINT owner_bot_automations_tools_check CHECK ((jsonb_typeof(script_tools_json) = 'array'::text)),
    CONSTRAINT owner_bot_automations_creator_check CHECK ((creator_kind = ANY (ARRAY['owner'::text, 'bot'::text]))),
    CONSTRAINT owner_bot_automations_failures_check CHECK ((consecutive_failures >= 0)),
    CONSTRAINT owner_bot_automations_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_bot_automations_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_automations_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_automations ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_automations FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_automations_service ON public.owner_bot_automations
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_automations_bot_idx ON public.owner_bot_automations USING btree (owner_user_id, bot_id) WHERE (deleted_at IS NULL);
CREATE INDEX owner_bot_automations_late_idx ON public.owner_bot_automations USING btree (late_after) WHERE ((enabled = true) AND (deleted_at IS NULL) AND (late_after IS NOT NULL) AND (late_notified_at IS NULL));

CREATE TABLE public.owner_bot_automation_runs (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    automation_id text NOT NULL,
    bot_id text NOT NULL,
    device_id text NOT NULL,
    scheduled_for timestamp with time zone NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    state text NOT NULL,
    missed_count integer DEFAULT 0 NOT NULL,
    stdout_excerpt text DEFAULT ''::text NOT NULL,
    error_text text DEFAULT ''::text NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT owner_bot_automation_runs_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_automation_runs_state_check CHECK ((state = ANY (ARRAY['running'::text, 'quiet'::text, 'woke_bot'::text, 'completed'::text, 'failed'::text, 'skipped'::text]))),
    CONSTRAINT owner_bot_automation_runs_stdout_check CHECK ((octet_length(stdout_excerpt) <= 16384)),
    CONSTRAINT owner_bot_automation_runs_auto_fkey FOREIGN KEY (automation_id) REFERENCES public.owner_bot_automations(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_automation_runs_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_automation_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_automation_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_automation_runs_service ON public.owner_bot_automation_runs
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_automation_runs_auto_idx ON public.owner_bot_automation_runs USING btree (automation_id, started_at DESC);

CREATE TABLE public.owner_bot_exchanges (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    kind text NOT NULL,
    from_bot_id text NOT NULL,
    to_bot_id text NOT NULL,
    from_job_id text DEFAULT ''::text NOT NULL,
    to_job_id text DEFAULT ''::text NOT NULL,
    device_id text DEFAULT ''::text NOT NULL,
    prompt text NOT NULL,
    response text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'queued'::text NOT NULL,
    effective_mode text DEFAULT 'ask'::text NOT NULL,
    taint_private boolean DEFAULT false NOT NULL,
    taint_outside boolean DEFAULT false NOT NULL,
    taint_sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    working_seconds integer DEFAULT 0 NOT NULL,
    cost_cents integer DEFAULT 0 NOT NULL,
    question_id text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT owner_bot_exchanges_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_exchanges_kind_check CHECK ((kind = ANY (ARRAY['ask'::text, 'delegate'::text]))),
    CONSTRAINT owner_bot_exchanges_state_check CHECK ((state = ANY (ARRAY['pending_approval'::text, 'queued'::text, 'running'::text, 'completed'::text, 'refused'::text, 'expired'::text, 'canceled'::text]))),
    CONSTRAINT owner_bot_exchanges_mode_check CHECK ((effective_mode = ANY (ARRAY['ask'::text, 'approved_ahead'::text, 'bypass'::text]))),
    CONSTRAINT owner_bot_exchanges_taint_check CHECK ((jsonb_typeof(taint_sources) = 'array'::text)),
    CONSTRAINT owner_bot_exchanges_diff_bots_check CHECK ((from_bot_id <> to_bot_id)),
    CONSTRAINT owner_bot_exchanges_from_fkey FOREIGN KEY (from_bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_exchanges_to_fkey FOREIGN KEY (to_bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_exchanges_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_exchanges ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_exchanges FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_exchanges_service ON public.owner_bot_exchanges
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_exchanges_from_idx ON public.owner_bot_exchanges USING btree (owner_user_id, from_bot_id, created_at DESC);
CREATE INDEX owner_bot_exchanges_to_idx ON public.owner_bot_exchanges USING btree (owner_user_id, to_bot_id, created_at DESC);

CREATE TABLE public.owner_bot_groups (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    name text NOT NULL,
    bot_ids text[] NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_groups_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_groups_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 128))),
    CONSTRAINT owner_bot_groups_bots_check CHECK (((cardinality(bot_ids) >= 2) AND (cardinality(bot_ids) <= 10))),
    CONSTRAINT owner_bot_groups_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_bot_groups_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_groups ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_groups FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_groups_service ON public.owner_bot_groups
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.owner_bot_group_messages (
    id text NOT NULL,
    group_id text NOT NULL,
    owner_user_id text NOT NULL,
    sender_kind text NOT NULL,
    sender_bot_id text DEFAULT ''::text NOT NULL,
    target_bot_id text DEFAULT ''::text NOT NULL,
    exchange_id text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    taint_private boolean DEFAULT false NOT NULL,
    taint_outside boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_group_messages_pkey PRIMARY KEY (id),
    CONSTRAINT owner_bot_group_messages_sender_check CHECK ((sender_kind = ANY (ARRAY['owner'::text, 'bot'::text]))),
    CONSTRAINT owner_bot_group_messages_body_check CHECK (((char_length(body) >= 1) AND (octet_length(body) <= 65536))),
    CONSTRAINT owner_bot_group_messages_group_fkey FOREIGN KEY (group_id) REFERENCES public.owner_bot_groups(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_group_messages_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_bot_group_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_group_messages FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_group_messages_service ON public.owner_bot_group_messages
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_bot_group_messages_group_idx ON public.owner_bot_group_messages USING btree (group_id, created_at ASC);

-- +goose Down

DROP TABLE IF EXISTS public.owner_bot_group_messages;
DROP TABLE IF EXISTS public.owner_bot_groups;
DROP TABLE IF EXISTS public.owner_bot_exchanges;
DROP TABLE IF EXISTS public.owner_bot_automation_runs;
DROP TABLE IF EXISTS public.owner_bot_automations;
DROP TABLE IF EXISTS public.owner_calendar_changes;
DROP TABLE IF EXISTS public.owner_calendar_events;
DROP TABLE IF EXISTS public.owner_calendar_settings;
