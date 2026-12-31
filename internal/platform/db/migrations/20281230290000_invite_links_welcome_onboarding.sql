-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_invite_links (
  id text NOT NULL,
  space_id text NOT NULL,
  code text NOT NULL,
  created_by_user_id text,
  role_id uuid,
  channel_ids text[] NOT NULL DEFAULT '{}'::text[],
  max_uses integer NOT NULL DEFAULT 0,
  uses integer NOT NULL DEFAULT 0,
  expires_at timestamp with time zone,
  revoked_at timestamp with time zone,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_invite_links_pkey PRIMARY KEY (id),
  CONSTRAINT space_invite_links_code_key UNIQUE (code),
  CONSTRAINT space_invite_links_max_uses_check CHECK (max_uses >= 0 AND max_uses <= 10000),
  CONSTRAINT space_invite_links_uses_check CHECK (uses >= 0),
  CONSTRAINT space_invite_links_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_invite_links_actor_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
  CONSTRAINT space_invite_links_role_fkey FOREIGN KEY (role_id) REFERENCES public.space_roles(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_invite_links_space_idx
  ON public.space_invite_links (space_id, created_at DESC);

ALTER TABLE public.space_invite_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_invite_links FORCE ROW LEVEL SECURITY;
CREATE POLICY space_invite_links_members ON public.space_invite_links
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.spaces
  ADD COLUMN IF NOT EXISTS welcome_message text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS welcome_checklist_json jsonb NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE public.spaces
  DROP CONSTRAINT IF EXISTS spaces_welcome_message_check;
ALTER TABLE public.spaces
  ADD CONSTRAINT spaces_welcome_message_check CHECK (char_length(welcome_message) <= 1000);

CREATE TABLE IF NOT EXISTS public.space_onboarding_questions (
  id text NOT NULL,
  space_id text NOT NULL,
  prompt text NOT NULL,
  multiple boolean NOT NULL DEFAULT true,
  required boolean NOT NULL DEFAULT false,
  "position" integer NOT NULL DEFAULT 0,
  options_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_onboarding_questions_pkey PRIMARY KEY (id),
  CONSTRAINT space_onboarding_questions_prompt_check CHECK (char_length(prompt) >= 1 AND char_length(prompt) <= 200),
  CONSTRAINT space_onboarding_questions_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS space_onboarding_questions_space_idx
  ON public.space_onboarding_questions (space_id, "position" ASC, created_at ASC);

ALTER TABLE public.space_onboarding_questions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_onboarding_questions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_onboarding_questions_members ON public.space_onboarding_questions
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_members
  ADD COLUMN IF NOT EXISTS onboarding_completed_at timestamp with time zone,
  ADD COLUMN IF NOT EXISTS welcome_dismissed_at timestamp with time zone,
  ADD COLUMN IF NOT EXISTS welcome_checked_ids text[] NOT NULL DEFAULT '{}'::text[];

-- +goose Down
ALTER TABLE public.space_members
  DROP COLUMN IF EXISTS welcome_checked_ids,
  DROP COLUMN IF EXISTS welcome_dismissed_at,
  DROP COLUMN IF EXISTS onboarding_completed_at;
DROP TABLE IF EXISTS public.space_onboarding_questions;
ALTER TABLE public.spaces
  DROP CONSTRAINT IF EXISTS spaces_welcome_message_check,
  DROP COLUMN IF EXISTS welcome_checklist_json,
  DROP COLUMN IF EXISTS welcome_message;
DROP TABLE IF EXISTS public.space_invite_links;
