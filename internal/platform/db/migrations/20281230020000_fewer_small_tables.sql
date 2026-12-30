-- +goose Up
-- One flow for every way to sign in through another service. What was under way ends: it lives ten minutes at most.
DROP TABLE public.google_reauthentication_tokens;
DROP TABLE public.google_sign_in_flows;
ALTER TABLE public.oauth_sign_in_flows
  ADD COLUMN reauthenticate_user_id text REFERENCES public.users(id) ON DELETE CASCADE,
  DROP CONSTRAINT oauth_sign_in_flows_provider_check,
  ADD CONSTRAINT oauth_sign_in_flows_provider_check CHECK (provider IN ('google', 'google_proof', 'github', 'apple'));

-- What someone chose to show as their status belongs to them.
ALTER TABLE public.users
  ADD COLUMN status text NOT NULL DEFAULT 'online' CHECK (status IN ('online', 'dnd', 'invisible')),
  ADD COLUMN status_text text CHECK (char_length(status_text) <= 128),
  ADD COLUMN status_emoji text CHECK (char_length(status_emoji) <= 32),
  ADD COLUMN status_expires_at timestamptz;
UPDATE public.users u SET status = s.chosen, status_text = s.custom_text, status_emoji = s.custom_emoji, status_expires_at = s.custom_expires_at
  FROM public.user_status s WHERE s.user_id = u.id;
DROP TABLE public.user_status;

-- A Space remembers the request that made it, so that a repeated one makes no second Space.
ALTER TABLE public.spaces ADD COLUMN creation_key text, ADD COLUMN creation_fingerprint text NOT NULL DEFAULT '';
UPDATE public.spaces s SET creation_key = r.user_id || ':' || r.idempotency_key, creation_fingerprint = r.request_fingerprint
  FROM public.space_creation_requests r WHERE r.space_id = s.id;
CREATE UNIQUE INDEX spaces_creation_key_idx ON public.spaces (creation_key);
DROP TABLE public.space_creation_requests;

-- How a team works is part of the team.
ALTER TABLE public.space_teams
  ADD COLUMN icon text NOT NULL DEFAULT '' CHECK (char_length(icon) <= 40),
  ADD COLUMN include_subtasks boolean NOT NULL DEFAULT true,
  ADD COLUMN tone smallint NOT NULL DEFAULT 0 CHECK (tone BETWEEN 0 AND 7),
  ADD COLUMN triage boolean NOT NULL DEFAULT false,
  ADD COLUMN triage_priority boolean NOT NULL DEFAULT false,
  ADD COLUMN estimates text NOT NULL DEFAULT '' CHECK (estimates IN ('', 'points', 'linear', 'sizes')),
  ADD COLUMN cycle_weeks smallint NOT NULL DEFAULT 0 CHECK (cycle_weeks BETWEEN 0 AND 8),
  ADD COLUMN cycle_weekday smallint NOT NULL DEFAULT 1 CHECK (cycle_weekday BETWEEN 0 AND 6),
  ADD COLUMN cycle_started boolean NOT NULL DEFAULT true,
  ADD COLUMN cycle_done boolean NOT NULL DEFAULT true,
  ADD COLUMN time_zone text NOT NULL DEFAULT '' CHECK (char_length(time_zone) <= 64);
UPDATE public.space_teams t SET icon = s.icon, include_subtasks = s.include_subtasks, tone = s.tone, triage = s.triage,
    triage_priority = s.triage_priority, estimates = s.estimates, cycle_weeks = s.cycle_weeks, cycle_weekday = s.cycle_weekday,
    cycle_started = s.cycle_started, cycle_done = s.cycle_done, time_zone = s.time_zone
  FROM public.space_team_setups s WHERE s.team_id = t.id;
DROP TABLE public.space_team_setups;

-- How far someone has read, in a channel or in a thread.
CREATE TABLE public.read_positions (
  user_id text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
  conversation_id text REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  thread_root_id text REFERENCES public.space_messages(id) ON DELETE CASCADE,
  place_id text NOT NULL GENERATED ALWAYS AS (COALESCE(thread_root_id, conversation_id)) STORED,
  read_message_seq bigint NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, place_id),
  CHECK (num_nonnulls(conversation_id, thread_root_id) = 1)
);
INSERT INTO public.read_positions(user_id, conversation_id, read_message_seq, updated_at)
  SELECT user_id, conversation_id, read_message_seq, updated_at FROM public.space_conversation_reads;
INSERT INTO public.read_positions(user_id, thread_root_id, read_message_seq, updated_at)
  SELECT user_id, thread_root_id, read_message_seq, updated_at FROM public.space_thread_reads;
CREATE INDEX read_positions_conversation_idx ON public.read_positions (conversation_id) WHERE conversation_id IS NOT NULL;
CREATE INDEX read_positions_thread_idx ON public.read_positions (thread_root_id) WHERE thread_root_id IS NOT NULL;
ALTER TABLE public.read_positions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.read_positions FORCE ROW LEVEL SECURITY;
CREATE POLICY read_positions_own ON public.read_positions
  USING (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id())
  WITH CHECK (public.misty_rls_is_service() OR user_id = public.misty_rls_user_id());
DROP TABLE public.space_conversation_reads;
DROP TABLE public.space_thread_reads;

-- What reaches someone: one row for each of their sign-ins, and one for each computer whose agents they set apart.
ALTER TABLE public.session_push_filters RENAME TO notification_settings;
ALTER POLICY session_push_filters_service ON public.notification_settings RENAME TO notification_settings_service;
ALTER TABLE public.notification_settings
  DROP CONSTRAINT session_push_filters_pkey,
  ALTER COLUMN session_hash DROP NOT NULL,
  ADD COLUMN host_device_id text CHECK (length(host_device_id) <= 128),
  ADD COLUMN severities_json jsonb CHECK (jsonb_typeof(severities_json) = 'object' AND octet_length(severities_json::text) <= 2048),
  ADD CONSTRAINT notification_settings_session_key UNIQUE (session_hash),
  ADD CONSTRAINT notification_settings_host_key UNIQUE (user_id, host_device_id),
  ADD CONSTRAINT notification_settings_one CHECK (num_nonnulls(session_hash, host_device_id) = 1);
INSERT INTO public.notification_settings(user_id, host_device_id, severities_json, updated_at)
  SELECT owner_user_id, host_device_id, severities_json, updated_at FROM public.owner_notification_preferences;
DROP TABLE public.owner_notification_preferences;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'These tables were moved into others; go back by restoring a backup from before'; END $$;
-- +goose StatementEnd
