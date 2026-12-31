-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_custom_emoji (
  id text NOT NULL,
  space_id text NOT NULL,
  name text NOT NULL,
  animated boolean NOT NULL DEFAULT false,
  mime_type text NOT NULL,
  object_key text NOT NULL,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_custom_emoji_pkey PRIMARY KEY (id),
  CONSTRAINT space_custom_emoji_space_name_key UNIQUE (space_id, name),
  CONSTRAINT space_custom_emoji_name_check CHECK (name ~ '^[a-z0-9_]{2,32}$'),
  CONSTRAINT space_custom_emoji_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_custom_emoji_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_custom_emoji_space_idx
  ON public.space_custom_emoji (space_id, created_at ASC);

ALTER TABLE public.space_custom_emoji ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_custom_emoji FORCE ROW LEVEL SECURITY;
CREATE POLICY space_custom_emoji_members ON public.space_custom_emoji
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.space_stickers (
  id text NOT NULL,
  space_id text NOT NULL,
  name text NOT NULL,
  tags text NOT NULL DEFAULT '',
  animated boolean NOT NULL DEFAULT false,
  mime_type text NOT NULL,
  object_key text NOT NULL,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_stickers_pkey PRIMARY KEY (id),
  CONSTRAINT space_stickers_name_check CHECK (char_length(name) >= 1 AND char_length(name) <= 48),
  CONSTRAINT space_stickers_tags_check CHECK (char_length(tags) <= 120),
  CONSTRAINT space_stickers_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_stickers_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_stickers_space_idx
  ON public.space_stickers (space_id, created_at ASC);

ALTER TABLE public.space_stickers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_stickers FORCE ROW LEVEL SECURITY;
CREATE POLICY space_stickers_members ON public.space_stickers
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.user_emoji_favorites (
  user_id text NOT NULL,
  favorites text[] NOT NULL DEFAULT '{}'::text[],
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT user_emoji_favorites_pkey PRIMARY KEY (user_id),
  CONSTRAINT user_emoji_favorites_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.user_emoji_favorites ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.user_emoji_favorites FORCE ROW LEVEL SECURITY;
CREATE POLICY user_emoji_favorites_owner ON public.user_emoji_favorites
  USING ((public.misty_rls_is_service() OR user_id = public.misty_rls_user_id()))
  WITH CHECK ((public.misty_rls_is_service() OR user_id = public.misty_rls_user_id()));

-- +goose Down
DROP TABLE IF EXISTS public.user_emoji_favorites;
DROP TABLE IF EXISTS public.space_stickers;
DROP TABLE IF EXISTS public.space_custom_emoji;
