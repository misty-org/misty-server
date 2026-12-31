-- +goose Up
ALTER TABLE public.space_conversations
  ADD COLUMN IF NOT EXISTS user_limit integer NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS voice_status text NOT NULL DEFAULT '';

ALTER TABLE public.space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_user_limit_check,
  DROP CONSTRAINT IF EXISTS space_conversations_voice_status_check;
ALTER TABLE public.space_conversations
  ADD CONSTRAINT space_conversations_user_limit_check CHECK (user_limit >= 0 AND user_limit <= 15),
  ADD CONSTRAINT space_conversations_voice_status_check CHECK (char_length(voice_status) <= 120);

-- +goose Down
ALTER TABLE public.space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_voice_status_check,
  DROP CONSTRAINT IF EXISTS space_conversations_user_limit_check,
  DROP COLUMN IF EXISTS voice_status,
  DROP COLUMN IF EXISTS user_limit;
