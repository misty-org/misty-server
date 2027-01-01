-- +goose Up
-- A run was once refused until it had read a page's permit. What it read isn't looked at anymore.
DROP TABLE public.owner_run_documents;

-- +goose Down
CREATE TABLE public.owner_run_documents (
    run_id text NOT NULL,
    space_id text DEFAULT ''::text NOT NULL,
    page text NOT NULL,
    version text NOT NULL,
    read_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_run_documents_pkey PRIMARY KEY (run_id, space_id, page),
    CONSTRAINT owner_run_documents_run_fkey FOREIGN KEY (run_id) REFERENCES public.owner_runs(id) ON DELETE CASCADE
);
ALTER TABLE public.owner_run_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_run_documents FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_run_documents_service ON public.owner_run_documents
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
