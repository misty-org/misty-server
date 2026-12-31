-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_automod_rules (
  id text NOT NULL,
  space_id text NOT NULL,
  name text NOT NULL,
  enabled boolean NOT NULL DEFAULT true,
  trigger_kind text NOT NULL,
  keywords text[] NOT NULL DEFAULT '{}'::text[],
  mention_limit integer NOT NULL DEFAULT 5,
  spam_count integer NOT NULL DEFAULT 5,
  spam_window_seconds integer NOT NULL DEFAULT 10,
  check_profiles boolean NOT NULL DEFAULT false,
  action_block boolean NOT NULL DEFAULT true,
  action_alert_conversation_id text,
  action_timeout_seconds integer NOT NULL DEFAULT 0,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  updated_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_automod_rules_pkey PRIMARY KEY (id),
  CONSTRAINT space_automod_rules_name_check CHECK (char_length(name) >= 1 AND char_length(name) <= 80),
  CONSTRAINT space_automod_rules_trigger_check CHECK (trigger_kind IN ('blocked_words', 'mention_limit', 'spam_burst')),
  CONSTRAINT space_automod_rules_mention_limit_check CHECK (mention_limit >= 1 AND mention_limit <= 50),
  CONSTRAINT space_automod_rules_spam_count_check CHECK (spam_count >= 2 AND spam_count <= 30),
  CONSTRAINT space_automod_rules_spam_window_check CHECK (spam_window_seconds >= 3 AND spam_window_seconds <= 120),
  CONSTRAINT space_automod_rules_timeout_check CHECK (action_timeout_seconds >= 0 AND action_timeout_seconds <= 604800),
  CONSTRAINT space_automod_rules_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_automod_rules_alert_conv_fkey FOREIGN KEY (action_alert_conversation_id) REFERENCES public.space_conversations(id) ON DELETE SET NULL,
  CONSTRAINT space_automod_rules_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_automod_rules_space_idx
  ON public.space_automod_rules (space_id, created_at ASC);

ALTER TABLE public.space_automod_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_automod_rules FORCE ROW LEVEL SECURITY;
CREATE POLICY space_automod_rules_members ON public.space_automod_rules
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_automod_rules;
