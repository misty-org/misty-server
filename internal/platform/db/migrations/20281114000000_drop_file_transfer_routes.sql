-- +goose Up

-- Files no longer move between a person's devices through this server.
DROP TABLE IF EXISTS public.file_transfer_routes;

-- +goose Down

CREATE TABLE IF NOT EXISTS public.file_transfer_routes (
    transfer_id text PRIMARY KEY,
    owner_url text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT file_transfer_routes_transfer_id_check CHECK (((char_length(transfer_id) >= 1) AND (char_length(transfer_id) <= 128))),
    CONSTRAINT file_transfer_routes_owner_url_check CHECK (((char_length(owner_url) >= 1) AND (char_length(owner_url) <= 256)))
);

CREATE INDEX IF NOT EXISTS file_transfer_routes_expires_at_idx ON public.file_transfer_routes USING btree (expires_at);

ALTER TABLE public.file_transfer_routes ENABLE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.file_transfer_routes FORCE ROW LEVEL SECURITY;

CREATE POLICY file_transfer_routes_service ON public.file_transfer_routes USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
