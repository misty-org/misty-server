-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_polls (
  id text NOT NULL,
  space_id text NOT NULL,
  conversation_id text,
  message_id text NOT NULL,
  question text NOT NULL,
  allow_multiple boolean NOT NULL DEFAULT false,
  ends_at timestamp with time zone,
  closed_at timestamp with time zone,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_polls_pkey PRIMARY KEY (id),
  CONSTRAINT space_polls_message_key UNIQUE (message_id),
  CONSTRAINT space_polls_question_check CHECK (char_length(btrim(question)) BETWEEN 1 AND 300),
  CONSTRAINT space_polls_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_polls_conversation_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  CONSTRAINT space_polls_message_fkey FOREIGN KEY (message_id) REFERENCES public.space_messages(id) ON DELETE CASCADE,
  CONSTRAINT space_polls_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_polls_open_ends_idx
  ON public.space_polls (ends_at)
  WHERE closed_at IS NULL AND ends_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS space_polls_space_idx
  ON public.space_polls (space_id, created_at DESC);

ALTER TABLE public.space_polls ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_polls FORCE ROW LEVEL SECURITY;
CREATE POLICY space_polls_members ON public.space_polls
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.space_poll_options (
  id text NOT NULL,
  poll_id text NOT NULL,
  space_id text NOT NULL,
  position integer NOT NULL,
  label text NOT NULL,
  CONSTRAINT space_poll_options_pkey PRIMARY KEY (id),
  CONSTRAINT space_poll_options_poll_pos_key UNIQUE (poll_id, position),
  CONSTRAINT space_poll_options_label_check CHECK (char_length(btrim(label)) BETWEEN 1 AND 120),
  CONSTRAINT space_poll_options_poll_fkey FOREIGN KEY (poll_id) REFERENCES public.space_polls(id) ON DELETE CASCADE,
  CONSTRAINT space_poll_options_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS space_poll_options_poll_idx
  ON public.space_poll_options (poll_id, position ASC);

ALTER TABLE public.space_poll_options ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_poll_options FORCE ROW LEVEL SECURITY;
CREATE POLICY space_poll_options_members ON public.space_poll_options
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.space_poll_votes (
  poll_id text NOT NULL,
  option_id text NOT NULL,
  space_id text NOT NULL,
  user_id text NOT NULL,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_poll_votes_pkey PRIMARY KEY (poll_id, option_id, user_id),
  CONSTRAINT space_poll_votes_poll_fkey FOREIGN KEY (poll_id) REFERENCES public.space_polls(id) ON DELETE CASCADE,
  CONSTRAINT space_poll_votes_option_fkey FOREIGN KEY (option_id) REFERENCES public.space_poll_options(id) ON DELETE CASCADE,
  CONSTRAINT space_poll_votes_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_poll_votes_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS space_poll_votes_user_idx
  ON public.space_poll_votes (user_id, poll_id);

ALTER TABLE public.space_poll_votes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_poll_votes FORCE ROW LEVEL SECURITY;
CREATE POLICY space_poll_votes_members ON public.space_poll_votes
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_poll_votes;
DROP TABLE IF EXISTS public.space_poll_options;
DROP TABLE IF EXISTS public.space_polls;
