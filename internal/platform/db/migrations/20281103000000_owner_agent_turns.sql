-- +goose Up

-- One row for each turn of a conversation. change orders every write, so a device can ask for what it has not seen.
CREATE SEQUENCE public.owner_agent_turns_change_seq;

CREATE TABLE public.owner_agent_turns (
    owner_user_id text NOT NULL,
    session_id text NOT NULL,
    id text NOT NULL,
    state text NOT NULL,
    document jsonb NOT NULL,
    byte_size integer NOT NULL,
    change bigint DEFAULT nextval('public.owner_agent_turns_change_seq'::regclass) NOT NULL,
    started_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_agent_turns_pkey PRIMARY KEY (session_id, id),
    CONSTRAINT owner_agent_turns_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_agent_turns_state_check CHECK ((state = ANY (ARRAY['running'::text, 'needs_you'::text, 'completed'::text, 'failed'::text, 'canceled'::text]))),
    CONSTRAINT owner_agent_turns_document_check CHECK ((jsonb_typeof(document) = 'object'::text)),
    CONSTRAINT owner_agent_turns_byte_size_check CHECK (((byte_size > 0) AND (byte_size <= 524288))),
    CONSTRAINT owner_agent_turns_session_id_fkey FOREIGN KEY (session_id) REFERENCES public.owner_agent_sessions(id) ON DELETE CASCADE,
    CONSTRAINT owner_agent_turns_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER SEQUENCE public.owner_agent_turns_change_seq OWNED BY public.owner_agent_turns.change;

ALTER TABLE public.owner_agent_turns ENABLE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.owner_agent_turns FORCE ROW LEVEL SECURITY;

CREATE POLICY owner_agent_turns_service ON public.owner_agent_turns USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX owner_agent_turns_page_idx ON public.owner_agent_turns USING btree (session_id, started_at DESC, id DESC);

CREATE INDEX owner_agent_turns_change_idx ON public.owner_agent_turns USING btree (session_id, change);

CREATE INDEX owner_agent_turns_owner_idx ON public.owner_agent_turns USING btree (owner_user_id) INCLUDE (byte_size);
