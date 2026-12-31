-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_calendar_events (
  id text NOT NULL,
  space_id text NOT NULL,
  conversation_id text,
  message_id text,
  title text NOT NULL,
  description text NOT NULL DEFAULT '',
  location text NOT NULL DEFAULT '',
  starts_at timestamp with time zone NOT NULL,
  ends_at timestamp with time zone,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_calendar_events_pkey PRIMARY KEY (id),
  CONSTRAINT space_calendar_events_message_key UNIQUE (message_id),
  CONSTRAINT space_calendar_events_title_check CHECK (char_length(btrim(title)) BETWEEN 1 AND 200),
  CONSTRAINT space_calendar_events_desc_check CHECK (char_length(description) <= 2000),
  CONSTRAINT space_calendar_events_loc_check CHECK (char_length(location) <= 300),
  CONSTRAINT space_calendar_events_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_calendar_events_conversation_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  CONSTRAINT space_calendar_events_message_fkey FOREIGN KEY (message_id) REFERENCES public.space_messages(id) ON DELETE CASCADE,
  CONSTRAINT space_calendar_events_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_calendar_events_space_starts_idx
  ON public.space_calendar_events (space_id, starts_at ASC);

ALTER TABLE public.space_calendar_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_calendar_events FORCE ROW LEVEL SECURITY;
CREATE POLICY space_calendar_events_members ON public.space_calendar_events
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.space_calendar_event_rsvps (
  event_id text NOT NULL,
  space_id text NOT NULL,
  user_id text NOT NULL,
  status text NOT NULL,
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_calendar_event_rsvps_pkey PRIMARY KEY (event_id, user_id),
  CONSTRAINT space_calendar_event_rsvps_status_check CHECK (status IN ('going', 'maybe', 'declined')),
  CONSTRAINT space_calendar_event_rsvps_event_fkey FOREIGN KEY (event_id) REFERENCES public.space_calendar_events(id) ON DELETE CASCADE,
  CONSTRAINT space_calendar_event_rsvps_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_calendar_event_rsvps_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS space_calendar_event_rsvps_user_idx
  ON public.space_calendar_event_rsvps (user_id, event_id);

ALTER TABLE public.space_calendar_event_rsvps ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_calendar_event_rsvps FORCE ROW LEVEL SECURITY;
CREATE POLICY space_calendar_event_rsvps_members ON public.space_calendar_event_rsvps
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_calendar_event_rsvps;
DROP TABLE IF EXISTS public.space_calendar_events;
