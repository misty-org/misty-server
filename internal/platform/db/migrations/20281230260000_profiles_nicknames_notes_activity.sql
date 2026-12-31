-- +goose Up
ALTER TABLE public.users
  ADD COLUMN IF NOT EXISTS display_name text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS about_me text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS pronouns text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS share_activity boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS activity_label text NOT NULL DEFAULT '';

-- +goose StatementBegin
DO $$
DECLARE
  c record;
BEGIN
  FOR c IN
    SELECT conname FROM pg_constraint
    WHERE conrelid = 'public.users'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
      AND pg_get_constraintdef(oid) LIKE '%invisible%'
  LOOP
    EXECUTE format('ALTER TABLE public.users DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$;
-- +goose StatementEnd

ALTER TABLE public.users
  ADD CONSTRAINT users_status_check CHECK (status IN ('online', 'idle', 'dnd', 'invisible')),
  ADD CONSTRAINT users_display_name_check CHECK (char_length(display_name) <= 64),
  ADD CONSTRAINT users_about_me_check CHECK (char_length(about_me) <= 300),
  ADD CONSTRAINT users_pronouns_check CHECK (char_length(pronouns) <= 40),
  ADD CONSTRAINT users_activity_label_check CHECK (activity_label IN ('', 'In a call', 'Working in Build'));

ALTER TABLE public.space_members
  ADD COLUMN IF NOT EXISTS nickname text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS space_avatar_version bigint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS space_avatar_object_key text;

ALTER TABLE public.space_members
  DROP CONSTRAINT IF EXISTS space_members_nickname_check;
ALTER TABLE public.space_members
  ADD CONSTRAINT space_members_nickname_check CHECK (char_length(nickname) <= 64);

CREATE TABLE IF NOT EXISTS public.user_person_notes (
  owner_user_id text NOT NULL,
  target_user_id text NOT NULL,
  note text NOT NULL DEFAULT '',
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT user_person_notes_pkey PRIMARY KEY (owner_user_id, target_user_id),
  CONSTRAINT user_person_notes_note_check CHECK (char_length(note) <= 500),
  CONSTRAINT user_person_notes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
  CONSTRAINT user_person_notes_target_fkey FOREIGN KEY (target_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.user_person_notes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.user_person_notes FORCE ROW LEVEL SECURITY;
CREATE POLICY user_person_notes_owner ON public.user_person_notes
  USING ((public.misty_rls_is_service() OR owner_user_id = public.misty_rls_user_id()))
  WITH CHECK ((public.misty_rls_is_service() OR owner_user_id = public.misty_rls_user_id()));

-- +goose Down
DROP TABLE IF EXISTS public.user_person_notes;
ALTER TABLE public.space_members
  DROP COLUMN IF EXISTS space_avatar_object_key,
  DROP COLUMN IF EXISTS space_avatar_version,
  DROP COLUMN IF EXISTS nickname;
ALTER TABLE public.users
  DROP CONSTRAINT IF EXISTS users_activity_label_check,
  DROP CONSTRAINT IF EXISTS users_pronouns_check,
  DROP CONSTRAINT IF EXISTS users_about_me_check,
  DROP CONSTRAINT IF EXISTS users_display_name_check,
  DROP COLUMN IF EXISTS activity_label,
  DROP COLUMN IF EXISTS share_activity,
  DROP COLUMN IF EXISTS pronouns,
  DROP COLUMN IF EXISTS about_me,
  DROP COLUMN IF EXISTS display_name;
