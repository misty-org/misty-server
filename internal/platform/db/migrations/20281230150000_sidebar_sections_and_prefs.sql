-- +goose Up
CREATE TABLE IF NOT EXISTS public.user_space_sidebar_prefs (
  user_id text NOT NULL,
  space_id text NOT NULL,
  sections jsonb NOT NULL DEFAULT '[]'::jsonb,
  favorites jsonb NOT NULL DEFAULT '[]'::jsonb,
  hide_muted boolean NOT NULL DEFAULT false,
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT user_space_sidebar_prefs_pkey PRIMARY KEY (user_id, space_id),
  CONSTRAINT user_space_sidebar_prefs_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
  CONSTRAINT user_space_sidebar_prefs_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);

ALTER TABLE public.user_space_sidebar_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.user_space_sidebar_prefs FORCE ROW LEVEL SECURITY;
CREATE POLICY user_space_sidebar_prefs_owner ON public.user_space_sidebar_prefs
  USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())))
  WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

-- +goose Down
DROP TABLE IF EXISTS public.user_space_sidebar_prefs;
