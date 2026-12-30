-- +goose Up
-- What people say about a task or a page. An answer names the comment it is under.
CREATE TABLE public.comments (
  id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
  space_id text NOT NULL REFERENCES public.spaces(id) ON DELETE CASCADE,
  task_id text REFERENCES public.space_tasks(id) ON DELETE CASCADE,
  artifact_id text REFERENCES public.space_artifacts(id) ON DELETE CASCADE,
  parent_id text REFERENCES public.comments(id) ON DELETE CASCADE,
  artifact_type text NOT NULL DEFAULT 'file' CHECK (artifact_type IN ('page', 'doc', 'sheet', 'slide', 'whiteboard', 'html', 'file')),
  anchor jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(anchor) = 'object' AND octet_length(anchor::text) <= 8192),
  author_user_id text REFERENCES public.users(id) ON DELETE SET NULL,
  actor_bot_id text NOT NULL DEFAULT '' CHECK (char_length(actor_bot_id) <= 128),
  actor_run_id text NOT NULL DEFAULT '' CHECK (char_length(actor_run_id) <= 128),
  body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 10000),
  mentions text[] NOT NULL DEFAULT '{}',
  resolved_by_user_id text REFERENCES public.users(id) ON DELETE SET NULL,
  resolved_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  edited_at timestamptz,
  deleted_at timestamptz,
  CHECK (num_nonnulls(task_id, artifact_id) = 1)
);
INSERT INTO public.comments(id, space_id, task_id, author_user_id, actor_bot_id, actor_run_id, body, resolved_by_user_id, resolved_at, created_at, updated_at, edited_at)
  SELECT id, space_id, task_id, author_user_id, actor_bot_id, actor_run_id, body, resolved_by_user_id, resolved_at, created_at, COALESCE(edited_at, created_at), edited_at
  FROM public.space_task_comments;
UPDATE public.comments c SET parent_id = t.parent_id FROM public.space_task_comments t WHERE t.id = c.id AND t.parent_id IS NOT NULL;
INSERT INTO public.comments(id, space_id, artifact_id, artifact_type, anchor, author_user_id, actor_bot_id, actor_run_id, body, mentions, resolved_by_user_id, resolved_at, created_at, updated_at, deleted_at)
  SELECT id, space_id, artifact_id, artifact_type, anchor, author_user_id, actor_bot_id, actor_run_id, body, mentions, resolved_by,
    CASE status WHEN 'resolved' THEN COALESCE(resolved_at, updated_at) END, created_at, updated_at, deleted_at FROM public.space_artifact_comments;
INSERT INTO public.comments(id, parent_id, space_id, artifact_id, author_user_id, actor_bot_id, actor_run_id, body, mentions, created_at, updated_at, deleted_at)
  SELECT id, thread_id, space_id, artifact_id, author_user_id, actor_bot_id, actor_run_id, body, mentions, created_at, updated_at, deleted_at
  FROM public.space_artifact_comment_replies;
CREATE INDEX comments_task_idx ON public.comments (task_id, created_at) WHERE task_id IS NOT NULL;
CREATE INDEX comments_artifact_idx ON public.comments (artifact_id, created_at) WHERE artifact_id IS NOT NULL;
CREATE INDEX comments_pages_idx ON public.comments (space_id, updated_at DESC) WHERE artifact_id IS NOT NULL AND parent_id IS NULL AND deleted_at IS NULL;
CREATE INDEX comments_parent_idx ON public.comments (parent_id, created_at) WHERE parent_id IS NOT NULL;
CREATE INDEX comments_author_idx ON public.comments (author_user_id) WHERE author_user_id IS NOT NULL;
CREATE INDEX comments_resolver_idx ON public.comments (resolved_by_user_id) WHERE resolved_by_user_id IS NOT NULL;
ALTER TABLE public.comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.comments FORCE ROW LEVEL SECURITY;
CREATE POLICY comments_read ON public.comments
  USING (public.misty_rls_is_service() OR (public.misty_is_space_member(space_id)
    AND (artifact_id IS NULL OR public.misty_sees_artifact(artifact_id, public.misty_rls_user_id()))))
  WITH CHECK (public.misty_rls_is_service());

-- One emoji from one person, on a message, a comment or a message to an agent in a shared workspace.
CREATE TABLE public.reactions (
  message_id text REFERENCES public.space_messages(id) ON DELETE CASCADE,
  comment_id text REFERENCES public.comments(id) ON DELETE CASCADE,
  turn_id text REFERENCES public.space_shared_turns(id) ON DELETE CASCADE,
  target_id text NOT NULL GENERATED ALWAYS AS (COALESCE(message_id, comment_id, turn_id)) STORED,
  space_id text NOT NULL REFERENCES public.spaces(id) ON DELETE CASCADE,
  user_id text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
  emoji text NOT NULL CHECK (char_length(emoji) BETWEEN 1 AND 64),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (target_id, user_id, emoji),
  CHECK (num_nonnulls(message_id, comment_id, turn_id) = 1)
);
INSERT INTO public.reactions(message_id, space_id, user_id, emoji, created_at) SELECT message_id, space_id, user_id, emoji, created_at FROM public.space_message_reactions;
INSERT INTO public.reactions(comment_id, space_id, user_id, emoji, created_at) SELECT comment_id, space_id, user_id, emoji, created_at FROM public.space_task_comment_reactions;
INSERT INTO public.reactions(turn_id, space_id, user_id, emoji, created_at) SELECT turn_id, space_id, user_id, emoji, created_at FROM public.space_shared_turn_reactions;
CREATE INDEX reactions_message_idx ON public.reactions (message_id) WHERE message_id IS NOT NULL;
CREATE INDEX reactions_comment_idx ON public.reactions (comment_id) WHERE comment_id IS NOT NULL;
CREATE INDEX reactions_turn_idx ON public.reactions (turn_id) WHERE turn_id IS NOT NULL;
CREATE INDEX reactions_space_idx ON public.reactions (space_id);
CREATE INDEX reactions_user_idx ON public.reactions (user_id);
ALTER TABLE public.reactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.reactions FORCE ROW LEVEL SECURITY;
CREATE POLICY reactions_read ON public.reactions
  USING (public.misty_rls_is_service() OR (public.misty_is_space_member(space_id)
    AND (message_id IS NULL OR public.misty_can_read_space_message(message_id))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM public.comments c WHERE c.id = comment_id))
    AND (turn_id IS NULL OR EXISTS (SELECT 1 FROM public.space_shared_turns t WHERE t.id = turn_id
      AND public.misty_sees_shared_workspace(t.workspace_id, public.misty_rls_user_id())))))
  WITH CHECK (public.misty_rls_is_service());
DROP TABLE public.space_message_reactions;
DROP TABLE public.space_task_comment_reactions;
DROP TABLE public.space_shared_turn_reactions;
DROP TABLE public.space_artifact_comment_replies;
DROP TABLE public.space_artifact_comments;
DROP TABLE public.space_task_comments;

-- A message knows itself whether it is pinned.
ALTER TABLE public.space_messages ADD COLUMN pinned_at timestamptz;
UPDATE public.space_messages m SET pinned_at = p.pinned_at FROM public.space_message_pins p WHERE p.message_id = m.id;
CREATE INDEX space_messages_pinned_idx ON public.space_messages (space_id, pinned_at DESC) WHERE pinned_at IS NOT NULL;
DROP TABLE public.space_message_pins;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'These tables were moved into others; go back by restoring a backup from before'; END $$;
-- +goose StatementEnd
