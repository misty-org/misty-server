-- +goose Up
ALTER TABLE space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_kind_check,
  ADD CONSTRAINT space_conversations_kind_check CHECK (kind = ANY (ARRAY['text'::text, 'voice'::text, 'forum'::text]));

ALTER TABLE space_conversations
  ADD COLUMN IF NOT EXISTS forum_guidelines text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS forum_require_tag boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS forum_default_layout text NOT NULL DEFAULT 'list'
    CHECK (forum_default_layout IN ('list', 'gallery'));

CREATE TABLE IF NOT EXISTS space_forum_tags (
  id text PRIMARY KEY,
  conversation_id text NOT NULL REFERENCES space_conversations(id) ON DELETE CASCADE,
  space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
  name text NOT NULL CHECK (char_length(trim(name)) BETWEEN 1 AND 40),
  emoji text NOT NULL DEFAULT '',
  moderated boolean NOT NULL DEFAULT false,
  position integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS space_forum_tags_conv_idx
  ON space_forum_tags (conversation_id, position, created_at);

ALTER TABLE space_forum_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_forum_tags FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS space_forum_tags_access ON space_forum_tags;
CREATE POLICY space_forum_tags_access ON space_forum_tags
  USING (misty_rls_is_service() OR misty_is_space_member(space_id))
  WITH CHECK (misty_rls_is_service() OR misty_is_space_member(space_id));

CREATE TABLE IF NOT EXISTS space_thread_tags (
  root_message_id text NOT NULL REFERENCES space_threads(root_message_id) ON DELETE CASCADE,
  tag_id text NOT NULL REFERENCES space_forum_tags(id) ON DELETE CASCADE,
  PRIMARY KEY (root_message_id, tag_id)
);

CREATE INDEX IF NOT EXISTS space_thread_tags_tag_idx
  ON space_thread_tags (tag_id);

ALTER TABLE space_thread_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_thread_tags FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS space_thread_tags_access ON space_thread_tags;
CREATE POLICY space_thread_tags_access ON space_thread_tags
  USING (
    misty_rls_is_service()
    OR EXISTS (
      SELECT 1 FROM space_threads st
      WHERE st.root_message_id = space_thread_tags.root_message_id
        AND misty_is_space_member(st.space_id)
    )
  )
  WITH CHECK (
    misty_rls_is_service()
    OR EXISTS (
      SELECT 1 FROM space_threads st
      WHERE st.root_message_id = space_thread_tags.root_message_id
        AND misty_is_space_member(st.space_id)
    )
  );

-- +goose Down
DROP TABLE IF EXISTS space_thread_tags;
DROP TABLE IF EXISTS space_forum_tags;
ALTER TABLE space_conversations
  DROP COLUMN IF EXISTS forum_default_layout,
  DROP COLUMN IF EXISTS forum_require_tag,
  DROP COLUMN IF EXISTS forum_guidelines;
ALTER TABLE space_conversations
  DROP CONSTRAINT IF EXISTS space_conversations_kind_check,
  ADD CONSTRAINT space_conversations_kind_check CHECK (kind = ANY (ARRAY['text'::text, 'voice'::text]));
