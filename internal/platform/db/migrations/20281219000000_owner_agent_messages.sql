-- +goose Up

-- Cross-computer relay queue for work-agent messages belonging strictly to one owner.
-- Both source and target devices must belong to owner_user_id and be confirmed & unrevoked.
-- Messages uncollected after 24 hours expire automatically; never shared into Spaces and purged on account deletion.

CREATE TABLE public.owner_agent_messages (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    from_device_id text NOT NULL,
    from_conversation_id text NOT NULL,
    from_label text DEFAULT ''::text NOT NULL,
    to_device_id text NOT NULL,
    to_conversation_id text NOT NULL,
    to_label text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    reply_to_id text,
    wait_for_reply boolean DEFAULT false NOT NULL,
    status text DEFAULT 'queued'::text NOT NULL,
    reply_body text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    delivered_at timestamp with time zone,
    replied_at timestamp with time zone,
    CONSTRAINT owner_agent_messages_pkey PRIMARY KEY (id),
    CONSTRAINT owner_agent_messages_id_check CHECK (((length(id) >= 1) AND (length(id) <= 128))),
    CONSTRAINT owner_agent_messages_from_device_check CHECK (((length(from_device_id) >= 1) AND (length(from_device_id) <= 128))),
    CONSTRAINT owner_agent_messages_to_device_check CHECK (((length(to_device_id) >= 1) AND (length(to_device_id) <= 128))),
    CONSTRAINT owner_agent_messages_from_conv_check CHECK (((length(from_conversation_id) >= 1) AND (length(from_conversation_id) <= 256))),
    CONSTRAINT owner_agent_messages_to_conv_check CHECK (((length(to_conversation_id) >= 1) AND (length(to_conversation_id) <= 256))),
    CONSTRAINT owner_agent_messages_from_label_check CHECK ((length(from_label) <= 256)),
    CONSTRAINT owner_agent_messages_to_label_check CHECK ((length(to_label) <= 256)),
    CONSTRAINT owner_agent_messages_body_check CHECK (((octet_length(body) >= 1) AND (octet_length(body) <= 1048576))),
    CONSTRAINT owner_agent_messages_reply_body_check CHECK (((reply_body IS NULL) OR (octet_length(reply_body) <= 1048576))),
    CONSTRAINT owner_agent_messages_status_check CHECK ((status = ANY (ARRAY['queued'::text, 'delivered'::text, 'replied'::text, 'expired'::text, 'failed'::text]))),
    CONSTRAINT owner_agent_messages_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT owner_agent_messages_reply_to_fkey FOREIGN KEY (reply_to_id) REFERENCES public.owner_agent_messages(id) ON DELETE SET NULL
);

ALTER TABLE public.owner_agent_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_agent_messages FORCE ROW LEVEL SECURITY;

CREATE POLICY owner_agent_messages_owner ON public.owner_agent_messages
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));

CREATE INDEX owner_agent_messages_owner_created_idx
    ON public.owner_agent_messages USING btree (owner_user_id, created_at DESC);

CREATE INDEX owner_agent_messages_target_pending_idx
    ON public.owner_agent_messages USING btree (owner_user_id, to_device_id, status, created_at ASC)
    WHERE (status = 'queued'::text);

-- +goose Down

DROP TABLE IF EXISTS public.owner_agent_messages;
