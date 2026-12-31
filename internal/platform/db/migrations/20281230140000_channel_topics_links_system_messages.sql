-- +goose Up
ALTER TABLE public.space_conversations
  ADD COLUMN IF NOT EXISTS topic text NOT NULL DEFAULT '',
  ADD CONSTRAINT space_conversations_topic_check CHECK (char_length(topic) <= 500);

ALTER TABLE public.spaces
  ADD COLUMN IF NOT EXISTS general_channel_topic text NOT NULL DEFAULT '',
  ADD CONSTRAINT spaces_general_channel_topic_check CHECK (char_length(general_channel_topic) <= 500);

ALTER TABLE public.space_messages
  ADD COLUMN IF NOT EXISTS sender_kind text NOT NULL DEFAULT 'person',
  ADD COLUMN IF NOT EXISTS system_kind text NOT NULL DEFAULT '',
  ADD CONSTRAINT space_messages_sender_kind_check CHECK (sender_kind IN ('person', 'system'));

CREATE TABLE IF NOT EXISTS public.space_channel_links (
  id text NOT NULL,
  space_id text NOT NULL,
  conversation_id text,
  kind text NOT NULL,
  label text NOT NULL,
  url text NOT NULL DEFAULT '',
  target_id text NOT NULL DEFAULT '',
  position integer NOT NULL DEFAULT 0,
  created_by_user_id text,
  created_at timestamp with time zone NOT NULL DEFAULT now(),
  CONSTRAINT space_channel_links_pkey PRIMARY KEY (id),
  CONSTRAINT space_channel_links_kind_check CHECK (kind IN ('url', 'artifact', 'file', 'task')),
  CONSTRAINT space_channel_links_label_check CHECK (char_length(label) >= 1 AND char_length(label) <= 120),
  CONSTRAINT space_channel_links_url_check CHECK (char_length(url) <= 2048),
  CONSTRAINT space_channel_links_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
  CONSTRAINT space_channel_links_conv_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  CONSTRAINT space_channel_links_creator_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS space_channel_links_place_idx
  ON public.space_channel_links (space_id, COALESCE(conversation_id, ''), position, created_at);

ALTER TABLE public.space_channel_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_channel_links FORCE ROW LEVEL SECURITY;
CREATE POLICY space_channel_links_members ON public.space_channel_links
  USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_channel_links;

ALTER TABLE public.space_messages
  DROP CONSTRAINT IF EXISTS space_messages_sender_kind_check,
  DROP COLUMN IF EXISTS system_kind,
  DROP COLUMN IF EXISTS sender_kind;

ALTER TABLE public.spaces
  DROP CONSTRAINT IF EXISTS spaces_general_channel_topic_check,
  DROP COLUMN IF EXISTS general_channel_topic;

ALTER TABLE public.space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_topic_check,
  DROP COLUMN IF EXISTS topic;
