-- +goose Up

-- TEAM-16: Per-sender switch per shared workspace allowing teammates to answer plain agent questions,
-- off by default, plus atomic first-valid-answer-wins question answer log.
ALTER TABLE public.space_shared_members
    ADD COLUMN allow_teammate_answers boolean DEFAULT false NOT NULL;

CREATE TABLE public.space_shared_turn_question_answers (
    turn_id text NOT NULL,
    workspace_id text NOT NULL,
    space_id text NOT NULL,
    request_id text NOT NULL,
    answered_by_user_id text,
    answer jsonb NOT NULL,
    delivered_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_turn_question_answers_pkey PRIMARY KEY (turn_id, request_id),
    CONSTRAINT space_shared_turn_question_answers_request_id_check CHECK (((char_length(request_id) >= 1) AND (char_length(request_id) <= 128))),
    CONSTRAINT space_shared_turn_question_answers_answer_check CHECK (((jsonb_typeof(answer) = 'object'::text) AND (octet_length((answer)::text) <= 65536))),
    CONSTRAINT space_shared_turn_question_answers_turn_fkey FOREIGN KEY (turn_id) REFERENCES public.space_shared_turns(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_question_answers_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_question_answers_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_question_answers_user_fkey FOREIGN KEY (answered_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX space_shared_turn_question_answers_ws_idx
    ON public.space_shared_turn_question_answers USING btree (workspace_id, turn_id, created_at);
CREATE INDEX space_shared_turn_question_answers_undelivered_idx
    ON public.space_shared_turn_question_answers USING btree (turn_id) WHERE (delivered_at IS NULL);
CREATE INDEX space_shared_turn_question_answers_user_idx
    ON public.space_shared_turn_question_answers USING btree (answered_by_user_id) WHERE (answered_by_user_id IS NOT NULL);

ALTER TABLE public.space_shared_turn_question_answers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_turn_question_answers FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_turn_question_answers_service ON public.space_shared_turn_question_answers
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- TEAM-05: Read-only Build chat sharing with chosen people in one Space.
-- Kept completely separate from owner_agent_turns RLS/routes; owner or viewer leaving the Space,
-- deleting the chat session, or deleting either account cascades immediately.
CREATE TABLE public.shared_build_chats (
    session_id text NOT NULL,
    owner_user_id text NOT NULL,
    space_id text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    engine_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT shared_build_chats_pkey PRIMARY KEY (session_id),
    CONSTRAINT shared_build_chats_session_id_check CHECK (((char_length(session_id) >= 1) AND (char_length(session_id) <= 128))),
    CONSTRAINT shared_build_chats_title_check CHECK ((char_length(title) <= 200)),
    CONSTRAINT shared_build_chats_engine_id_check CHECK ((char_length(engine_id) <= 128)),
    CONSTRAINT shared_build_chats_session_fkey FOREIGN KEY (session_id) REFERENCES public.owner_agent_sessions(id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chats_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chats_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chats_owner_member_fkey FOREIGN KEY (space_id, owner_user_id) REFERENCES public.space_members(space_id, user_id) ON DELETE CASCADE
);

CREATE INDEX shared_build_chats_owner_idx ON public.shared_build_chats USING btree (owner_user_id, updated_at DESC);
CREATE INDEX shared_build_chats_space_idx ON public.shared_build_chats USING btree (space_id, updated_at DESC);

ALTER TABLE public.shared_build_chats ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.shared_build_chats FORCE ROW LEVEL SECURITY;
CREATE POLICY shared_build_chats_service ON public.shared_build_chats
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.shared_build_chat_viewers (
    session_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT shared_build_chat_viewers_pkey PRIMARY KEY (session_id, user_id),
    CONSTRAINT shared_build_chat_viewers_chat_fkey FOREIGN KEY (session_id) REFERENCES public.shared_build_chats(session_id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chat_viewers_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chat_viewers_member_fkey FOREIGN KEY (space_id, user_id) REFERENCES public.space_members(space_id, user_id) ON DELETE CASCADE
);

CREATE INDEX shared_build_chat_viewers_user_idx ON public.shared_build_chat_viewers USING btree (user_id, space_id, created_at DESC);
CREATE INDEX shared_build_chat_viewers_space_user_idx ON public.shared_build_chat_viewers USING btree (space_id, user_id);

ALTER TABLE public.shared_build_chat_viewers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.shared_build_chat_viewers FORCE ROW LEVEL SECURITY;
CREATE POLICY shared_build_chat_viewers_service ON public.shared_build_chat_viewers
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.shared_build_chat_viewers;
DROP TABLE IF EXISTS public.shared_build_chats;
DROP TABLE IF EXISTS public.space_shared_turn_question_answers;
ALTER TABLE public.space_shared_members
    DROP COLUMN IF EXISTS allow_teammate_answers;
