-- +goose Up

-- People a Build chat is shared with only read it, so what they once did in a chat on a computer of its own goes.
DROP TABLE public.shared_build_chat_actions;
ALTER TABLE public.shared_build_chat_viewers
    DROP COLUMN level,
    DROP COLUMN typing_until;
ALTER TABLE public.shared_build_chats
    DROP COLUMN in_machine,
    DROP COLUMN host_device_id,
    DROP COLUMN live;

-- +goose Down

ALTER TABLE public.shared_build_chats
    ADD COLUMN in_machine boolean DEFAULT false NOT NULL,
    ADD COLUMN host_device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN live jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD CONSTRAINT shared_build_chats_host_device_id_check CHECK ((char_length(host_device_id) <= 160)),
    ADD CONSTRAINT shared_build_chats_live_check CHECK (((jsonb_typeof(live) = 'object'::text) AND (octet_length((live)::text) <= 131072)));
ALTER TABLE public.shared_build_chat_viewers
    ADD COLUMN level text DEFAULT 'read'::text NOT NULL,
    ADD COLUMN typing_until timestamp with time zone,
    ADD CONSTRAINT shared_build_chat_viewers_level_check CHECK ((level = ANY (ARRAY['read'::text, 'work'::text])));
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
