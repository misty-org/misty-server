-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_threads (
  root_message_id text NOT NULL,
  space_id text NOT NULL,
  conversation_id text,
  name text NOT NULL,
  state text NOT NULL DEFAULT 'open',
  is_private boolean NOT NULL DEFAULT false,
  auto_close_hours integer NOT NULL DEFAULT 168,
  created_by_user_id text,
  closed_by_user_id text,
  closed_at timestamp with time zone,
  last_reply_at timestamp with time zone NOT NULL DEFAULT now(),
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_threads_pkey PRIMARY KEY (root_message_id),
  CONSTRAINT space_threads_name_check CHECK (char_length(name) >= 1 AND char_length(name) <= 120),
  CONSTRAINT space_threads_state_check CHECK (state IN ('open', 'closed', 'locked')),
  CONSTRAINT space_threads_auto_close_check CHECK (auto_close_hours >= 0 AND auto_close_hours <= 8760),
  CONSTRAINT space_threads_root_fkey FOREIGN KEY (root_message_id) REFERENCES public.space_messages(id) ON DELETE CASCADE,
  CONSTRAINT space_threads_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_threads_conv_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  CONSTRAINT space_threads_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
  CONSTRAINT space_threads_closer_fkey FOREIGN KEY (closed_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_threads_channel_idx
  ON public.space_threads (space_id, COALESCE(conversation_id, ''), state, last_reply_at DESC);

CREATE TABLE IF NOT EXISTS public.space_thread_members (
  root_message_id text NOT NULL,
  user_id text NOT NULL,
  muted boolean NOT NULL DEFAULT false,
  added_by_user_id text,
  joined_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_thread_members_pkey PRIMARY KEY (root_message_id, user_id),
  CONSTRAINT space_thread_members_thread_fkey FOREIGN KEY (root_message_id) REFERENCES public.space_threads(root_message_id) ON DELETE CASCADE,
  CONSTRAINT space_thread_members_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
  CONSTRAINT space_thread_members_added_by_fkey FOREIGN KEY (added_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_thread_members_user_idx
  ON public.space_thread_members (user_id, root_message_id);

ALTER TABLE public.space_threads ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_threads FORCE ROW LEVEL SECURITY;
CREATE POLICY space_threads_members ON public.space_threads
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_thread_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_thread_members FORCE ROW LEVEL SECURITY;
CREATE POLICY space_thread_members_access ON public.space_thread_members
  USING (
    public.misty_rls_is_service() OR EXISTS (
      SELECT 1 FROM public.space_threads t
      WHERE t.root_message_id = root_message_id AND public.misty_is_space_member(t.space_id)
    )
  )
  WITH CHECK (public.misty_rls_is_service());

-- Backfill existing threads so old threads become named records without losing history.
INSERT INTO public.space_threads (
  root_message_id, space_id, conversation_id, name, state, is_private,
  created_by_user_id, last_reply_at, created_at, updated_at
)
SELECT
  m.id,
  m.space_id,
  m.conversation_id,
  COALESCE(
    NULLIF(
      left(
        btrim(regexp_replace(
          COALESCE((SELECT string_agg(COALESCE(span->>'text', span->>'label', ''), '')
            FROM jsonb_array_elements(m.content) span), ''),
          '\s+', ' ', 'g'
        )),
        80
      ),
      ''
    ),
    'Thread'
  ),
  'open',
  false,
  m.sender_user_id,
  stats.last_reply_at,
  m.created_at,
  stats.last_reply_at
FROM public.space_messages m
JOIN (
  SELECT thread_root_id, MAX(created_at) AS last_reply_at
  FROM public.space_messages
  WHERE thread_root_id IS NOT NULL
  GROUP BY thread_root_id
) stats ON stats.thread_root_id = m.id
ON CONFLICT (root_message_id) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS public.space_thread_members;
DROP TABLE IF EXISTS public.space_threads;
