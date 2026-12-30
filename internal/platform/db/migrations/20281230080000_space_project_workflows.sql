-- +goose Up
CREATE TABLE public.space_project_workflows (
    id text NOT NULL,
    space_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    definition_json jsonb DEFAULT '{}'::jsonb NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_by_user_id text,
    updated_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_project_workflows_pkey PRIMARY KEY (id),
    CONSTRAINT space_project_workflows_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_project_workflows_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 120))),
    CONSTRAINT space_project_workflows_description_check CHECK ((char_length(description) <= 2000)),
    CONSTRAINT space_project_workflows_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_project_workflows_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_project_workflows_created_by_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_project_workflows_updated_by_fkey FOREIGN KEY (updated_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_project_workflows_project ON public.space_project_workflows USING btree (space_id, project_id, updated_at DESC);

ALTER TABLE public.space_project_workflows ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_project_workflows FORCE ROW LEVEL SECURITY;
CREATE POLICY space_project_workflows_members ON public.space_project_workflows
    USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
    WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_project_workflows;
