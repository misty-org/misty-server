-- +goose Up

-- Unified comment threads and replies across Space Library artifacts (pages, docs, sheets,
-- slides, whiteboards, HTML previews, and files), plus mention notification records for both
-- unified artifact comments and collaborative page comments.

CREATE TABLE public.space_artifact_comments (
    id text NOT NULL,
    space_id text NOT NULL,
    artifact_id text NOT NULL,
    artifact_type text DEFAULT 'file'::text NOT NULL,
    anchor jsonb DEFAULT '{}'::jsonb NOT NULL,
    author_user_id text,
    actor_bot_id text DEFAULT ''::text NOT NULL,
    actor_run_id text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    mentions text[] DEFAULT '{}'::text[] NOT NULL,
    status text DEFAULT 'open'::text NOT NULL,
    resolved_by text,
    resolved_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT space_artifact_comments_pkey PRIMARY KEY (id),
    CONSTRAINT space_artifact_comments_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_artifact_comments_type_check CHECK ((artifact_type = ANY (ARRAY['page'::text, 'doc'::text, 'sheet'::text, 'slide'::text, 'whiteboard'::text, 'html'::text, 'file'::text]))),
    CONSTRAINT space_artifact_comments_anchor_check CHECK (((jsonb_typeof(anchor) = 'object'::text) AND (octet_length(anchor::text) <= 8192))),
    CONSTRAINT space_artifact_comments_body_check CHECK (((char_length(body) >= 1) AND (char_length(body) <= 10000))),
    CONSTRAINT space_artifact_comments_status_check CHECK ((status = ANY (ARRAY['open'::text, 'resolved'::text]))),
    CONSTRAINT space_artifact_comments_actor_bot_check CHECK ((char_length(actor_bot_id) <= 128)),
    CONSTRAINT space_artifact_comments_actor_run_check CHECK ((char_length(actor_run_id) <= 128)),
    CONSTRAINT space_artifact_comments_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_artifact_comments_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES public.space_artifacts(id) ON DELETE CASCADE,
    CONSTRAINT space_artifact_comments_author_user_id_fkey FOREIGN KEY (author_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_artifact_comments_resolved_by_fkey FOREIGN KEY (resolved_by) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX space_artifact_comments_artifact_status_idx
    ON public.space_artifact_comments USING btree (space_id, artifact_id, status, created_at)
    WHERE (deleted_at IS NULL);
CREATE INDEX space_artifact_comments_artifact_created_idx
    ON public.space_artifact_comments USING btree (artifact_id, created_at)
    WHERE (deleted_at IS NULL);
CREATE INDEX space_artifact_comments_author_idx
    ON public.space_artifact_comments USING btree (author_user_id)
    WHERE (author_user_id IS NOT NULL);
CREATE INDEX space_artifact_comments_resolved_by_idx
    ON public.space_artifact_comments USING btree (resolved_by)
    WHERE (resolved_by IS NOT NULL);

ALTER TABLE public.space_artifact_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_artifact_comments FORCE ROW LEVEL SECURITY;

CREATE POLICY space_artifact_comments_members ON public.space_artifact_comments
    USING ((public.misty_rls_is_service() OR public.misty_sees_artifact(artifact_id, public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (public.misty_sees_artifact(artifact_id, public.misty_rls_user_id()) AND (author_user_id = public.misty_rls_user_id()))));

CREATE TABLE public.space_artifact_comment_replies (
    id text NOT NULL,
    thread_id text NOT NULL,
    space_id text NOT NULL,
    artifact_id text NOT NULL,
    author_user_id text,
    actor_bot_id text DEFAULT ''::text NOT NULL,
    actor_run_id text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    mentions text[] DEFAULT '{}'::text[] NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT space_artifact_comment_replies_pkey PRIMARY KEY (id),
    CONSTRAINT space_artifact_comment_replies_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_artifact_comment_replies_body_check CHECK (((char_length(body) >= 1) AND (char_length(body) <= 10000))),
    CONSTRAINT space_artifact_comment_replies_actor_bot_check CHECK ((char_length(actor_bot_id) <= 128)),
    CONSTRAINT space_artifact_comment_replies_actor_run_check CHECK ((char_length(actor_run_id) <= 128)),
    CONSTRAINT space_artifact_comment_replies_thread_id_fkey FOREIGN KEY (thread_id) REFERENCES public.space_artifact_comments(id) ON DELETE CASCADE,
    CONSTRAINT space_artifact_comment_replies_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_artifact_comment_replies_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES public.space_artifacts(id) ON DELETE CASCADE,
    CONSTRAINT space_artifact_comment_replies_author_user_id_fkey FOREIGN KEY (author_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX space_artifact_comment_replies_thread_idx
    ON public.space_artifact_comment_replies USING btree (thread_id, created_at)
    WHERE (deleted_at IS NULL);
CREATE INDEX space_artifact_comment_replies_artifact_idx
    ON public.space_artifact_comment_replies USING btree (space_id, artifact_id)
    WHERE (deleted_at IS NULL);
CREATE INDEX space_artifact_comment_replies_author_idx
    ON public.space_artifact_comment_replies USING btree (author_user_id)
    WHERE (author_user_id IS NOT NULL);

ALTER TABLE public.space_artifact_comment_replies ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_artifact_comment_replies FORCE ROW LEVEL SECURITY;

CREATE POLICY space_artifact_comment_replies_members ON public.space_artifact_comment_replies
    USING ((public.misty_rls_is_service() OR public.misty_sees_artifact(artifact_id, public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (public.misty_sees_artifact(artifact_id, public.misty_rls_user_id()) AND (author_user_id = public.misty_rls_user_id()))));

-- Mention alerts for both unified artifact comments and collaborative page comments.
CREATE TABLE public.space_comment_mentions (
    id text NOT NULL,
    space_id text NOT NULL,
    artifact_id text NOT NULL,
    thread_id text DEFAULT ''::text NOT NULL,
    reply_id text DEFAULT ''::text NOT NULL,
    mentioned_user_id text NOT NULL,
    actor_user_id text,
    source text DEFAULT 'artifact'::text NOT NULL,
    excerpt text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    read_at timestamp with time zone,
    CONSTRAINT space_comment_mentions_pkey PRIMARY KEY (id),
    CONSTRAINT space_comment_mentions_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_comment_mentions_thread_check CHECK ((char_length(thread_id) <= 128)),
    CONSTRAINT space_comment_mentions_reply_check CHECK ((char_length(reply_id) <= 128)),
    CONSTRAINT space_comment_mentions_source_check CHECK ((source = ANY (ARRAY['artifact'::text, 'page'::text]))),
    CONSTRAINT space_comment_mentions_excerpt_check CHECK ((char_length(excerpt) <= 240)),
    CONSTRAINT space_comment_mentions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_comment_mentions_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES public.space_artifacts(id) ON DELETE CASCADE,
    CONSTRAINT space_comment_mentions_mentioned_user_id_fkey FOREIGN KEY (mentioned_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_comment_mentions_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE UNIQUE INDEX space_comment_mentions_dedup_idx
    ON public.space_comment_mentions USING btree (mentioned_user_id, artifact_id, thread_id, reply_id);
CREATE INDEX space_comment_mentions_user_created_idx
    ON public.space_comment_mentions USING btree (mentioned_user_id, created_at DESC);
CREATE INDEX space_comment_mentions_artifact_idx
    ON public.space_comment_mentions USING btree (space_id, artifact_id);

ALTER TABLE public.space_comment_mentions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_comment_mentions FORCE ROW LEVEL SECURITY;

CREATE POLICY space_comment_mentions_owner ON public.space_comment_mentions
    USING ((public.misty_rls_is_service() OR (mentioned_user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.space_comment_mentions;
DROP TABLE IF EXISTS public.space_artifact_comment_replies;
DROP TABLE IF EXISTS public.space_artifact_comments;
