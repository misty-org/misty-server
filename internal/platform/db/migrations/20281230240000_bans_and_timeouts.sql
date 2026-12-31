-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_bans (
  space_id text NOT NULL,
  user_id text NOT NULL,
  banned_by_user_id text,
  reason text NOT NULL DEFAULT '',
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_bans_pkey PRIMARY KEY (space_id, user_id),
  CONSTRAINT space_bans_reason_check CHECK (char_length(reason) <= 500),
  CONSTRAINT space_bans_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_bans_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
  CONSTRAINT space_bans_actor_fkey FOREIGN KEY (banned_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_bans_space_created_idx
  ON public.space_bans (space_id, created_at DESC);

ALTER TABLE public.space_bans ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_bans FORCE ROW LEVEL SECURITY;
CREATE POLICY space_bans_members ON public.space_bans
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_members
  ADD COLUMN IF NOT EXISTS timed_out_until timestamp with time zone;

-- +goose Down
ALTER TABLE public.space_members
  DROP COLUMN IF EXISTS timed_out_until;

DROP TABLE IF EXISTS public.space_bans;
