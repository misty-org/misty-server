-- +goose Up

-- A Build chat can run its commands in a small computer of its own.
ALTER TABLE public.owner_build_threads DROP CONSTRAINT owner_build_threads_worktree_mode_check;
ALTER TABLE public.owner_build_threads ADD CONSTRAINT owner_build_threads_worktree_mode_check
    CHECK ((worktree_mode = ANY (ARRAY['local'::text, 'worktree'::text, 'machine'::text])));

-- Only for such a chat its owner can let chosen people of the Space work in it. The computer the chat runs on says
-- whether it does, and `live` is what that computer lets them see besides the turns: what waits in line, which
-- questions they may answer, and the previews that are up.
ALTER TABLE public.shared_build_chats
    ADD COLUMN in_machine boolean DEFAULT false NOT NULL,
    ADD COLUMN host_device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN live jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD CONSTRAINT shared_build_chats_host_device_id_check CHECK ((char_length(host_device_id) <= 160)),
    ADD CONSTRAINT shared_build_chats_live_check CHECK (((jsonb_typeof(live) = 'object'::text) AND (octet_length((live)::text) <= 131072)));

ALTER TABLE public.shared_build_chat_viewers
    ADD COLUMN level text DEFAULT 'read'::text NOT NULL,
    ADD COLUMN here_at timestamp with time zone,
    ADD COLUMN typing_until timestamp with time zone,
    -- When the owner asked this person to carry on with the work in a copy of their own.
    ADD COLUMN handed_at timestamp with time zone,
    ADD CONSTRAINT shared_build_chat_viewers_level_check CHECK ((level = ANY (ARRAY['read'::text, 'work'::text])));

-- What someone other than the owner did in the chat. It waits here until the owner's computer takes it, checks it
-- again and says how it went. The first answer to a question counts, which the partial index holds.
CREATE TABLE public.shared_build_chat_actions (
    id text NOT NULL,
    session_id text NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    request_id text DEFAULT ''::text NOT NULL,
    body jsonb DEFAULT '{}'::jsonb NOT NULL,
    state text DEFAULT 'waiting'::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    turn_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT shared_build_chat_actions_pkey PRIMARY KEY (session_id, id),
    CONSTRAINT shared_build_chat_actions_id_check CHECK (((char_length(id) >= 8) AND (char_length(id) <= 64))),
    CONSTRAINT shared_build_chat_actions_kind_check CHECK ((kind = ANY (ARRAY['message'::text, 'steer'::text, 'stop'::text, 'answer'::text, 'unqueue'::text]))),
    CONSTRAINT shared_build_chat_actions_state_check CHECK ((state = ANY (ARRAY['waiting'::text, 'taken'::text, 'done'::text, 'refused'::text]))),
    CONSTRAINT shared_build_chat_actions_request_check CHECK (((char_length(request_id) <= 128) AND ((kind <> 'answer'::text) OR (request_id <> ''::text)))),
    CONSTRAINT shared_build_chat_actions_body_check CHECK (((jsonb_typeof(body) = 'object'::text) AND (octet_length((body)::text) <= 65536))),
    CONSTRAINT shared_build_chat_actions_reason_check CHECK ((char_length(reason) <= 500)),
    CONSTRAINT shared_build_chat_actions_turn_check CHECK ((char_length(turn_id) <= 128)),
    CONSTRAINT shared_build_chat_actions_chat_fkey FOREIGN KEY (session_id) REFERENCES public.shared_build_chats(session_id) ON DELETE CASCADE,
    CONSTRAINT shared_build_chat_actions_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX shared_build_chat_actions_first_answer_idx
    ON public.shared_build_chat_actions USING btree (session_id, request_id) WHERE ((kind = 'answer'::text) AND (state <> 'refused'::text));
CREATE INDEX shared_build_chat_actions_waiting_idx
    ON public.shared_build_chat_actions USING btree (session_id, created_at) WHERE (state = 'waiting'::text);
CREATE INDEX shared_build_chat_actions_recent_idx
    ON public.shared_build_chat_actions USING btree (session_id, created_at DESC);
CREATE INDEX shared_build_chat_actions_user_idx
    ON public.shared_build_chat_actions USING btree (user_id, created_at DESC);

ALTER TABLE public.shared_build_chat_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.shared_build_chat_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY shared_build_chat_actions_service ON public.shared_build_chat_actions
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.shared_build_chat_actions;
ALTER TABLE public.shared_build_chat_viewers
    DROP COLUMN IF EXISTS level,
    DROP COLUMN IF EXISTS here_at,
    DROP COLUMN IF EXISTS typing_until,
    DROP COLUMN IF EXISTS handed_at;
ALTER TABLE public.shared_build_chats
    DROP COLUMN IF EXISTS in_machine,
    DROP COLUMN IF EXISTS host_device_id,
    DROP COLUMN IF EXISTS live;
UPDATE public.owner_build_threads SET worktree_mode = 'worktree' WHERE worktree_mode = 'machine';
ALTER TABLE public.owner_build_threads DROP CONSTRAINT IF EXISTS owner_build_threads_worktree_mode_check;
ALTER TABLE public.owner_build_threads ADD CONSTRAINT owner_build_threads_worktree_mode_check
    CHECK ((worktree_mode = ANY (ARRAY['local'::text, 'worktree'::text])));
