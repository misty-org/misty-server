-- +goose Up

-- TEAM-09: Versioned history of Space permission documents and Space-wide plain-language approval policies.
-- Every saved change or restore inserts a new monotonic revision; older revisions are never overwritten.
CREATE TABLE public.space_permission_document_history (
    id text NOT NULL,
    space_id text NOT NULL,
    page text NOT NULL,
    revision bigint NOT NULL,
    rules jsonb NOT NULL,
    plain_policy jsonb,
    summary text DEFAULT ''::text NOT NULL,
    updated_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_permission_document_history_pkey PRIMARY KEY (id),
    CONSTRAINT space_permission_document_history_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_permission_document_history_page_check CHECK ((page = ANY (ARRAY['social'::text, 'tasks'::text, 'library'::text, 'work'::text, 'plain_policy'::text]))),
    CONSTRAINT space_permission_document_history_revision_check CHECK ((revision >= 1)),
    CONSTRAINT space_permission_document_history_rules_check CHECK (((jsonb_typeof(rules) = 'object'::text) AND (octet_length((rules)::text) <= 131072))),
    CONSTRAINT space_permission_document_history_plain_policy_check CHECK (((plain_policy IS NULL) OR ((jsonb_typeof(plain_policy) = 'object'::text) AND (octet_length((plain_policy)::text) <= 65536)))),
    CONSTRAINT space_permission_document_history_summary_check CHECK ((char_length(summary) <= 280)),
    CONSTRAINT space_permission_document_history_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_permission_document_history_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX space_permission_document_history_space_page_rev_uidx
    ON public.space_permission_document_history USING btree (space_id, page, revision);
CREATE INDEX space_permission_document_history_space_created_idx
    ON public.space_permission_document_history USING btree (space_id, created_at DESC);
CREATE INDEX space_permission_document_history_updated_by_idx
    ON public.space_permission_document_history USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_permission_document_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_permission_document_history FORCE ROW LEVEL SECURITY;
CREATE POLICY space_permission_document_history_members ON public.space_permission_document_history
    USING ((public.misty_rls_is_service() OR ((public.misty_rls_user_id() <> ''::text) AND public.misty_is_space_member(space_id))))
    WITH CHECK (public.misty_rls_is_service());

-- TEAM-09: Current Space-wide plain-language approval policy (Ask first / Never allow / Notes / Environment).
-- Combines with each member's personal policy so the stricter rule always wins; never loosens personal rules.
CREATE TABLE public.space_team_approval_policies (
    space_id text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    plain_policy jsonb NOT NULL,
    summary text DEFAULT ''::text NOT NULL,
    updated_by text,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_team_approval_policies_pkey PRIMARY KEY (space_id),
    CONSTRAINT space_team_approval_policies_revision_check CHECK ((revision >= 1)),
    CONSTRAINT space_team_approval_policies_policy_check CHECK (((jsonb_typeof(plain_policy) = 'object'::text) AND (octet_length((plain_policy)::text) <= 65536))),
    CONSTRAINT space_team_approval_policies_summary_check CHECK ((char_length(summary) <= 280)),
    CONSTRAINT space_team_approval_policies_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_team_approval_policies_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_team_approval_policies_updated_by_idx
    ON public.space_team_approval_policies USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_team_approval_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_team_approval_policies FORCE ROW LEVEL SECURITY;
CREATE POLICY space_team_approval_policies_members ON public.space_team_approval_policies
    USING ((public.misty_rls_is_service() OR ((public.misty_rls_user_id() <> ''::text) AND public.misty_is_space_member(space_id))))
    WITH CHECK (public.misty_rls_is_service());

-- TEAM-10: Space-managed Team skills (Markdown + optional companion text files, strictly non-secret).
CREATE TABLE public.space_team_skills (
    id text NOT NULL,
    space_id text NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    version text DEFAULT '1.0.0'::text NOT NULL,
    content_markdown text NOT NULL,
    files_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    updated_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_team_skills_pkey PRIMARY KEY (id),
    CONSTRAINT space_team_skills_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_team_skills_slug_check CHECK ((slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$'::text)),
    CONSTRAINT space_team_skills_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 128))),
    CONSTRAINT space_team_skills_description_check CHECK ((char_length(description) <= 1000)),
    CONSTRAINT space_team_skills_version_check CHECK (((char_length(version) >= 1) AND (char_length(version) <= 64))),
    CONSTRAINT space_team_skills_markdown_check CHECK (((octet_length(content_markdown) >= 1) AND (octet_length(content_markdown) <= 262144))),
    CONSTRAINT space_team_skills_files_check CHECK (((jsonb_typeof(files_json) = 'array'::text) AND (octet_length((files_json)::text) <= 524288))),
    CONSTRAINT space_team_skills_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_team_skills_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX space_team_skills_space_slug_uidx
    ON public.space_team_skills USING btree (space_id, slug);
CREATE INDEX space_team_skills_space_updated_idx
    ON public.space_team_skills USING btree (space_id, updated_at DESC);
CREATE INDEX space_team_skills_updated_by_idx
    ON public.space_team_skills USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_team_skills ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_team_skills FORCE ROW LEVEL SECURITY;
CREATE POLICY space_team_skills_members ON public.space_team_skills
    USING ((public.misty_rls_is_service() OR ((public.misty_rls_user_id() <> ''::text) AND public.misty_is_space_member(space_id))))
    WITH CHECK (public.misty_rls_is_service());

-- TEAM-10: Space-managed Team MCP server declarations.
-- Strictly non-secret metadata only: env_keys_json and headers_keys_json store key NAMES, never values.
CREATE TABLE public.space_team_mcp_servers (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    transport text NOT NULL,
    command text DEFAULT ''::text NOT NULL,
    args_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    url text DEFAULT ''::text NOT NULL,
    env_keys_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    headers_keys_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    disabled_tools_json jsonb DEFAULT '[]'::jsonb NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    updated_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_team_mcp_servers_pkey PRIMARY KEY (id),
    CONSTRAINT space_team_mcp_servers_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_team_mcp_servers_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 128))),
    CONSTRAINT space_team_mcp_servers_description_check CHECK ((char_length(description) <= 1000)),
    CONSTRAINT space_team_mcp_servers_transport_check CHECK ((transport = ANY (ARRAY['stdio'::text, 'http'::text, 'sse'::text]))),
    CONSTRAINT space_team_mcp_servers_command_check CHECK ((char_length(command) <= 512)),
    CONSTRAINT space_team_mcp_servers_args_check CHECK (((jsonb_typeof(args_json) = 'array'::text) AND (octet_length((args_json)::text) <= 16384))),
    CONSTRAINT space_team_mcp_servers_url_check CHECK ((char_length(url) <= 2048)),
    CONSTRAINT space_team_mcp_servers_env_keys_check CHECK (((jsonb_typeof(env_keys_json) = 'array'::text) AND (octet_length((env_keys_json)::text) <= 8192))),
    CONSTRAINT space_team_mcp_servers_headers_keys_check CHECK (((jsonb_typeof(headers_keys_json) = 'array'::text) AND (octet_length((headers_keys_json)::text) <= 8192))),
    CONSTRAINT space_team_mcp_servers_disabled_tools_check CHECK (((jsonb_typeof(disabled_tools_json) = 'array'::text) AND (octet_length((disabled_tools_json)::text) <= 16384))),
    CONSTRAINT space_team_mcp_servers_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_team_mcp_servers_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX space_team_mcp_servers_space_name_uidx
    ON public.space_team_mcp_servers USING btree (space_id, lower(name));
CREATE INDEX space_team_mcp_servers_space_updated_idx
    ON public.space_team_mcp_servers USING btree (space_id, updated_at DESC);
CREATE INDEX space_team_mcp_servers_updated_by_idx
    ON public.space_team_mcp_servers USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_team_mcp_servers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_team_mcp_servers FORCE ROW LEVEL SECURITY;
CREATE POLICY space_team_mcp_servers_members ON public.space_team_mcp_servers
    USING ((public.misty_rls_is_service() OR ((public.misty_rls_user_id() <> ''::text) AND public.misty_is_space_member(space_id))))
    WITH CHECK (public.misty_rls_is_service());

-- TEAM-11: Space-wide shared model-selection guide (strictly non-secret plain-text guidance).
CREATE TABLE public.space_team_model_guides (
    space_id text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    content text DEFAULT ''::text NOT NULL,
    updated_by text,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_team_model_guides_pkey PRIMARY KEY (space_id),
    CONSTRAINT space_team_model_guides_revision_check CHECK ((revision >= 1)),
    CONSTRAINT space_team_model_guides_content_check CHECK ((octet_length(content) <= 32768)),
    CONSTRAINT space_team_model_guides_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_team_model_guides_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_team_model_guides_updated_by_idx
    ON public.space_team_model_guides USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_team_model_guides ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_team_model_guides FORCE ROW LEVEL SECURITY;
CREATE POLICY space_team_model_guides_members ON public.space_team_model_guides
    USING ((public.misty_rls_is_service() OR ((public.misty_rls_user_id() <> ''::text) AND public.misty_is_space_member(space_id))))
    WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.space_team_model_guides;
DROP TABLE IF EXISTS public.space_team_mcp_servers;
DROP TABLE IF EXISTS public.space_team_skills;
DROP TABLE IF EXISTS public.space_team_approval_policies;
DROP TABLE IF EXISTS public.space_permission_document_history;
