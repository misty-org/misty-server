-- +goose Up

-- A project several people work in together. It is a Space's content, apart from everyone's own workspaces.
CREATE TABLE public.space_shared_workspaces (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    repo_url text NOT NULL,
    base_branch text NOT NULL,
    branch text NOT NULL,
    setup jsonb DEFAULT '[]'::jsonb NOT NULL,
    setup_version integer DEFAULT 1 NOT NULL,
    engine_id text NOT NULL,
    created_by text,
    state text DEFAULT 'active'::text NOT NULL,
    stop_reason text DEFAULT ''::text NOT NULL,
    stopped_by_turn text DEFAULT ''::text NOT NULL,
    -- The number of the newest change to any of its turns.
    last_change bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    archived_at timestamp with time zone,
    CONSTRAINT space_shared_workspaces_pkey PRIMARY KEY (id),
    CONSTRAINT space_shared_workspaces_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_shared_workspaces_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 120))),
    CONSTRAINT space_shared_workspaces_branch_check CHECK (((branch <> base_branch) AND (branch ~~ 'misty/shared/%'::text))),
    CONSTRAINT space_shared_workspaces_setup_check CHECK (((jsonb_typeof(setup) = 'array'::text) AND (octet_length((setup)::text) <= 65536))),
    CONSTRAINT space_shared_workspaces_state_check CHECK ((state = ANY (ARRAY['active'::text, 'stopped'::text]))),
    CONSTRAINT space_shared_workspaces_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspaces_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_shared_workspaces_space_idx ON public.space_shared_workspaces USING btree (space_id, created_at);
CREATE INDEX space_shared_workspaces_created_by_idx ON public.space_shared_workspaces USING btree (created_by) WHERE (created_by IS NOT NULL);
-- Two workspaces that push to the same branch would undo the one-turn-at-a-time rule.
CREATE UNIQUE INDEX space_shared_workspaces_branch_idx ON public.space_shared_workspaces USING btree (space_id, repo_url, branch) WHERE (archived_at IS NULL);
ALTER TABLE public.space_shared_workspaces ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_workspaces FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_workspaces_service ON public.space_shared_workspaces
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- Who joined, on which computer, and how far its checklist is. Leaving the Space leaves these too.
CREATE TABLE public.space_shared_members (
    workspace_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    device_id text NOT NULL,
    project_ready boolean DEFAULT false NOT NULL,
    setup_version integer DEFAULT 0 NOT NULL,
    agent_ready boolean DEFAULT false NOT NULL,
    joined_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_members_pkey PRIMARY KEY (workspace_id, user_id),
    CONSTRAINT space_shared_members_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_members_member_fkey FOREIGN KEY (space_id, user_id) REFERENCES public.space_members(space_id, user_id) ON DELETE CASCADE,
    CONSTRAINT space_shared_members_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX space_shared_members_member_idx ON public.space_shared_members USING btree (space_id, user_id);
CREATE INDEX space_shared_members_user_idx ON public.space_shared_members USING btree (user_id);
ALTER TABLE public.space_shared_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_members FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_members_service ON public.space_shared_members
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.space_shared_chats (
    id text NOT NULL,
    workspace_id text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    created_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_chats_pkey PRIMARY KEY (id),
    CONSTRAINT space_shared_chats_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_shared_chats_title_check CHECK ((char_length(title) <= 200)),
    CONSTRAINT space_shared_chats_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_chats_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_shared_chats_workspace_idx ON public.space_shared_chats USING btree (workspace_id, created_at);
CREATE INDEX space_shared_chats_created_by_idx ON public.space_shared_chats USING btree (created_by) WHERE (created_by IS NOT NULL);
ALTER TABLE public.space_shared_chats ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_chats FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_chats_service ON public.space_shared_chats
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- One message and what came of it. It runs on its sender's computer when its turn comes.
CREATE TABLE public.space_shared_turns (
    id text NOT NULL,
    workspace_id text NOT NULL,
    chat_id text NOT NULL,
    user_id text,
    device_id text DEFAULT ''::text NOT NULL,
    engine_id text DEFAULT ''::text NOT NULL,
    body text NOT NULL,
    state text DEFAULT 'queued'::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    canceled_by text,
    "position" bigint DEFAULT 0 NOT NULL,
    document json,
    -- The number the computer gave the newest document it sent, so a late one never replaces a newer one.
    sent bigint DEFAULT 0 NOT NULL,
    commit_id text DEFAULT ''::text NOT NULL,
    change bigint DEFAULT 0 NOT NULL,
    stop_asked boolean DEFAULT false NOT NULL,
    claimed_until timestamp with time zone,
    -- Since when it has been first in the queue, and since when its computer has been away while it was.
    first_since timestamp with time zone,
    away_since timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    CONSTRAINT space_shared_turns_pkey PRIMARY KEY (id),
    CONSTRAINT space_shared_turns_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_shared_turns_state_check CHECK ((state = ANY (ARRAY['queued'::text, 'running'::text, 'done'::text, 'failed'::text, 'canceled'::text, 'skipped'::text]))),
    CONSTRAINT space_shared_turns_document_check CHECK ((octet_length((document)::text) <= 524288)),
    CONSTRAINT space_shared_turns_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turns_chat_fkey FOREIGN KEY (chat_id) REFERENCES public.space_shared_chats(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turns_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_shared_turns_canceled_by_fkey FOREIGN KEY (canceled_by) REFERENCES public.users(id) ON DELETE SET NULL
);
-- Two computers can never run at the same time, whatever asks for it.
CREATE UNIQUE INDEX space_shared_turns_running_idx ON public.space_shared_turns USING btree (workspace_id) WHERE (state = 'running'::text);
CREATE INDEX space_shared_turns_queue_idx ON public.space_shared_turns USING btree (workspace_id, "position") WHERE (state = 'queued'::text);
CREATE INDEX space_shared_turns_chat_idx ON public.space_shared_turns USING btree (chat_id, created_at, id);
CREATE INDEX space_shared_turns_change_idx ON public.space_shared_turns USING btree (chat_id, change);
CREATE INDEX space_shared_turns_user_idx ON public.space_shared_turns USING btree (user_id) WHERE (user_id IS NOT NULL);
CREATE INDEX space_shared_turns_canceled_by_idx ON public.space_shared_turns USING btree (canceled_by) WHERE (canceled_by IS NOT NULL);
ALTER TABLE public.space_shared_turns ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_turns FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_turns_service ON public.space_shared_turns
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE public.space_shared_turns;
DROP TABLE public.space_shared_chats;
DROP TABLE public.space_shared_members;
DROP TABLE public.space_shared_workspaces;
