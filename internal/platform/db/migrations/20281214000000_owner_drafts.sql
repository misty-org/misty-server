-- +goose Up

-- Private unsent composer drafts synced across the owner's own confirmed devices.
-- Never shared into Spaces, never readable by RunPasses, and purged on account deletion.

CREATE TABLE public.owner_drafts (
    user_id text NOT NULL,
    draft_key text NOT NULL,
    target_kind text DEFAULT 'thread'::text NOT NULL,
    target_id text DEFAULT ''::text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    folder_label text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    device_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT owner_drafts_pkey PRIMARY KEY (user_id, draft_key),
    CONSTRAINT owner_drafts_key_check CHECK (((length(draft_key) >= 1) AND (length(draft_key) <= 256))),
    CONSTRAINT owner_drafts_target_kind_check CHECK ((target_kind = ANY (ARRAY['thread'::text, 'workspace'::text, 'bot'::text, 'shared'::text, 'page'::text, 'other'::text]))),
    CONSTRAINT owner_drafts_target_id_check CHECK ((length(target_id) <= 256)),
    CONSTRAINT owner_drafts_title_check CHECK ((length(title) <= 256)),
    CONSTRAINT owner_drafts_folder_label_check CHECK ((length(folder_label) <= 256)),
    CONSTRAINT owner_drafts_body_check CHECK (((octet_length(body) >= 1) AND (octet_length(body) <= 65536))),
    CONSTRAINT owner_drafts_device_id_check CHECK ((length(device_id) <= 128)),
    CONSTRAINT owner_drafts_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_drafts ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_drafts FORCE ROW LEVEL SECURITY;

CREATE POLICY owner_drafts_owner ON public.owner_drafts
    USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

CREATE INDEX owner_drafts_user_updated_idx
    ON public.owner_drafts USING btree (user_id, updated_at DESC);

-- +goose Down

DROP TABLE IF EXISTS public.owner_drafts;
