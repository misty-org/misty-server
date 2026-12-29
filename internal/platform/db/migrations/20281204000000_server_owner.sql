-- +goose Up

-- The single account that owns this server, claimed with a one-time owner code.
CREATE TABLE public.server_owner (
    id boolean DEFAULT true NOT NULL,
    user_id text NOT NULL,
    claimed_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT server_owner_pkey PRIMARY KEY (id),
    CONSTRAINT server_owner_singleton_check CHECK (id),
    CONSTRAINT server_owner_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT
);
ALTER TABLE public.server_owner ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.server_owner FORCE ROW LEVEL SECURITY;
CREATE POLICY server_owner_service ON public.server_owner
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- One-time codes printed on the server so its owner can claim it. Only SHA-256 hashes are stored.
CREATE TABLE public.server_owner_codes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    code_hash bytea NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    max_attempts integer DEFAULT 5 NOT NULL,
    used_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT server_owner_codes_pkey PRIMARY KEY (id),
    CONSTRAINT server_owner_codes_hash_len_check CHECK ((octet_length(code_hash) = 32)),
    CONSTRAINT server_owner_codes_attempts_check CHECK (((attempts >= 0) AND (max_attempts > 0)))
);
CREATE INDEX server_owner_codes_active_idx ON public.server_owner_codes USING btree (created_at DESC) WHERE (used_at IS NULL);
ALTER TABLE public.server_owner_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.server_owner_codes FORCE ROW LEVEL SECURITY;
CREATE POLICY server_owner_codes_service ON public.server_owner_codes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE public.server_owner_codes;
DROP TABLE public.server_owner;
