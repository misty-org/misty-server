-- +goose Up
ALTER TABLE public.space_conversations
  ADD COLUMN IF NOT EXISTS archived_at timestamp with time zone,
  ADD COLUMN IF NOT EXISTS archived_by_user_id text REFERENCES public.users(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS is_announcement boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS public.space_category_permissions (
  category_id text NOT NULL REFERENCES public.space_channel_categories(id) ON DELETE CASCADE,
  role_id uuid REFERENCES public.space_roles(id) ON DELETE CASCADE,
  user_id text REFERENCES public.users(id) ON DELETE CASCADE,
  allow text[] NOT NULL DEFAULT '{}'::text[],
  deny text[] NOT NULL DEFAULT '{}'::text[],
  CONSTRAINT space_category_permissions_subject_check CHECK ((role_id IS NOT NULL) <> (user_id IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS space_category_permissions_role_uidx
  ON public.space_category_permissions (category_id, role_id) WHERE role_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS space_category_permissions_user_uidx
  ON public.space_category_permissions (category_id, user_id) WHERE user_id IS NOT NULL;

ALTER TABLE public.space_category_permissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_category_permissions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_category_permissions_members ON public.space_category_permissions
  USING (
    public.misty_rls_is_service() OR EXISTS (
      SELECT 1 FROM public.space_channel_categories cc
      WHERE cc.id = category_id AND public.misty_is_space_member(cc.space_id)
    )
  )
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_category_permissions;

ALTER TABLE public.space_conversations
  DROP COLUMN IF EXISTS is_announcement,
  DROP COLUMN IF EXISTS archived_by_user_id,
  DROP COLUMN IF EXISTS archived_at;
