-- +goose Up

-- Private Build thread index synced across the owner's own confirmed devices so threads
-- created on an offline computer remain visible and readable (read-only) from other devices.
-- Never shared into Spaces and purged on account deletion.

CREATE TABLE public.owner_build_threads (
    owner_user_id text NOT NULL,
    thread_id text NOT NULL,
    host_device_id text DEFAULT ''::text NOT NULL,
    host_device_name text DEFAULT ''::text NOT NULL,
    folder_id text DEFAULT ''::text NOT NULL,
    folder_name text DEFAULT ''::text NOT NULL,
    folder_path text DEFAULT ''::text NOT NULL,
    checkout_path text DEFAULT ''::text NOT NULL,
    worktree_mode text DEFAULT 'local'::text NOT NULL,
    worktree_branch text DEFAULT ''::text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    engine text DEFAULT ''::text NOT NULL,
    archived boolean DEFAULT false NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_build_threads_pkey PRIMARY KEY (owner_user_id, thread_id),
    CONSTRAINT owner_build_threads_thread_id_check CHECK (((length(thread_id) >= 1) AND (length(thread_id) <= 128))),
    CONSTRAINT owner_build_threads_host_device_id_check CHECK ((length(host_device_id) <= 160)),
    CONSTRAINT owner_build_threads_host_device_name_check CHECK ((length(host_device_name) <= 128)),
    CONSTRAINT owner_build_threads_folder_id_check CHECK ((length(folder_id) <= 128)),
    CONSTRAINT owner_build_threads_folder_name_check CHECK ((length(folder_name) <= 256)),
    CONSTRAINT owner_build_threads_folder_path_check CHECK ((length(folder_path) <= 1024)),
    CONSTRAINT owner_build_threads_checkout_path_check CHECK ((length(checkout_path) <= 1024)),
    CONSTRAINT owner_build_threads_worktree_mode_check CHECK ((worktree_mode = ANY (ARRAY['local'::text, 'worktree'::text]))),
    CONSTRAINT owner_build_threads_worktree_branch_check CHECK ((length(worktree_branch) <= 256)),
    CONSTRAINT owner_build_threads_title_check CHECK ((length(title) <= 256)),
    CONSTRAINT owner_build_threads_engine_check CHECK ((length(engine) <= 64)),
    CONSTRAINT owner_build_threads_user_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_build_threads ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_build_threads FORCE ROW LEVEL SECURITY;

CREATE POLICY owner_build_threads_owner ON public.owner_build_threads
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));

CREATE INDEX owner_build_threads_owner_updated_idx
    ON public.owner_build_threads USING btree (owner_user_id, updated_at DESC);

-- +goose Down

DROP TABLE IF EXISTS public.owner_build_threads;
