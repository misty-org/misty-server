-- +goose Up

-- Scoped access, team sharing, and ownership transfers for shared workspaces.
ALTER TABLE public.space_shared_workspaces
    ADD COLUMN access_scope text DEFAULT 'space'::text NOT NULL,
    ADD COLUMN owner_team_id text,
    ADD CONSTRAINT space_shared_workspaces_access_scope_check CHECK ((access_scope = ANY (ARRAY['space'::text, 'restricted'::text]))),
    ADD CONSTRAINT space_shared_workspaces_owner_team_fkey FOREIGN KEY (owner_team_id) REFERENCES public.space_teams(id) ON DELETE SET NULL;

CREATE INDEX space_shared_workspaces_owner_team_idx
    ON public.space_shared_workspaces USING btree (owner_team_id) WHERE (owner_team_id IS NOT NULL);

-- Explicit per-workspace members when access_scope is 'restricted'.
CREATE TABLE public.space_shared_workspace_members (
    workspace_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    added_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_workspace_members_pkey PRIMARY KEY (workspace_id, user_id),
    CONSTRAINT space_shared_workspace_members_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_members_member_fkey FOREIGN KEY (space_id, user_id) REFERENCES public.space_members(space_id, user_id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_members_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_members_added_by_fkey FOREIGN KEY (added_by) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX space_shared_workspace_members_space_user_idx
    ON public.space_shared_workspace_members USING btree (space_id, user_id);
CREATE INDEX space_shared_workspace_members_user_idx
    ON public.space_shared_workspace_members USING btree (user_id);
CREATE INDEX space_shared_workspace_members_added_by_idx
    ON public.space_shared_workspace_members USING btree (added_by) WHERE (added_by IS NOT NULL);

ALTER TABLE public.space_shared_workspace_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_workspace_members FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_workspace_members_access ON public.space_shared_workspace_members
    USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());

-- Space teams attached to a shared workspace; every team member gets access in one step.
CREATE TABLE public.space_shared_workspace_teams (
    workspace_id text NOT NULL,
    team_id text NOT NULL,
    added_by text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_workspace_teams_pkey PRIMARY KEY (workspace_id, team_id),
    CONSTRAINT space_shared_workspace_teams_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_teams_team_fkey FOREIGN KEY (team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_teams_added_by_fkey FOREIGN KEY (added_by) REFERENCES public.users(id) ON DELETE SET NULL
);

CREATE INDEX space_shared_workspace_teams_team_idx
    ON public.space_shared_workspace_teams USING btree (team_id);
CREATE INDEX space_shared_workspace_teams_added_by_idx
    ON public.space_shared_workspace_teams USING btree (added_by) WHERE (added_by IS NOT NULL);

ALTER TABLE public.space_shared_workspace_teams ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_workspace_teams FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_workspace_teams_access ON public.space_shared_workspace_teams
    USING ((public.misty_rls_is_service() OR public.misty_sees_team(team_id, public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());

-- Pending and resolved invites scoped to a single shared workspace (email, username, or GitHub handle).
CREATE TABLE public.space_shared_workspace_invites (
    id text NOT NULL,
    space_id text NOT NULL,
    workspace_id text NOT NULL,
    identifier_kind text NOT NULL,
    identifier text NOT NULL,
    invited_user_id text,
    invited_by_user_id text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    expires_at timestamp with time zone DEFAULT (now() + '7 days'::interval) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    CONSTRAINT space_shared_workspace_invites_pkey PRIMARY KEY (id),
    CONSTRAINT space_shared_workspace_invites_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_shared_workspace_invites_kind_check CHECK ((identifier_kind = ANY (ARRAY['email'::text, 'username'::text, 'github_handle'::text]))),
    CONSTRAINT space_shared_workspace_invites_identifier_check CHECK (((char_length(identifier) >= 1) AND (char_length(identifier) <= 320))),
    CONSTRAINT space_shared_workspace_invites_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'accepted'::text, 'declined'::text, 'canceled'::text, 'expired'::text]))),
    CONSTRAINT space_shared_workspace_invites_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_invites_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_invites_invited_user_fkey FOREIGN KEY (invited_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_invites_invited_by_fkey FOREIGN KEY (invited_by_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX space_shared_workspace_invites_pending_idx
    ON public.space_shared_workspace_invites USING btree (workspace_id, identifier_kind, lower(identifier))
    WHERE (status = 'pending'::text);
CREATE INDEX space_shared_workspace_invites_workspace_idx
    ON public.space_shared_workspace_invites USING btree (workspace_id, created_at DESC);
CREATE INDEX space_shared_workspace_invites_space_status_idx
    ON public.space_shared_workspace_invites USING btree (space_id, status);
CREATE INDEX space_shared_workspace_invites_invited_user_idx
    ON public.space_shared_workspace_invites USING btree (invited_user_id) WHERE (invited_user_id IS NOT NULL);
CREATE INDEX space_shared_workspace_invites_invited_by_idx
    ON public.space_shared_workspace_invites USING btree (invited_by_user_id);

ALTER TABLE public.space_shared_workspace_invites ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_workspace_invites FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_workspace_invites_access ON public.space_shared_workspace_invites
    USING ((public.misty_rls_is_service() OR (invited_user_id = public.misty_rls_user_id()) OR (invited_by_user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());

-- Ownership transfer requests to another Space member or Space team, with a 7-day acceptance window.
CREATE TABLE public.space_shared_workspace_transfers (
    id text NOT NULL,
    space_id text NOT NULL,
    workspace_id text NOT NULL,
    from_user_id text NOT NULL,
    to_user_id text,
    to_team_id text,
    message text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    expires_at timestamp with time zone DEFAULT (now() + '7 days'::interval) NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    CONSTRAINT space_shared_workspace_transfers_pkey PRIMARY KEY (id),
    CONSTRAINT space_shared_workspace_transfers_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_shared_workspace_transfers_target_check CHECK (((to_user_id IS NOT NULL) <> (to_team_id IS NOT NULL))),
    CONSTRAINT space_shared_workspace_transfers_message_check CHECK ((char_length(message) <= 500)),
    CONSTRAINT space_shared_workspace_transfers_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'accepted'::text, 'declined'::text, 'canceled'::text, 'expired'::text]))),
    CONSTRAINT space_shared_workspace_transfers_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_transfers_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_transfers_from_user_fkey FOREIGN KEY (from_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_transfers_to_user_fkey FOREIGN KEY (to_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_workspace_transfers_to_team_fkey FOREIGN KEY (to_team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX space_shared_workspace_transfers_pending_idx
    ON public.space_shared_workspace_transfers USING btree (workspace_id)
    WHERE (status = 'pending'::text);
CREATE INDEX space_shared_workspace_transfers_space_idx
    ON public.space_shared_workspace_transfers USING btree (space_id, status, created_at DESC);
CREATE INDEX space_shared_workspace_transfers_from_idx
    ON public.space_shared_workspace_transfers USING btree (from_user_id);
CREATE INDEX space_shared_workspace_transfers_to_user_idx
    ON public.space_shared_workspace_transfers USING btree (to_user_id, status) WHERE (to_user_id IS NOT NULL);
CREATE INDEX space_shared_workspace_transfers_to_team_idx
    ON public.space_shared_workspace_transfers USING btree (to_team_id, status) WHERE (to_team_id IS NOT NULL);

ALTER TABLE public.space_shared_workspace_transfers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_workspace_transfers FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_workspace_transfers_access ON public.space_shared_workspace_transfers
    USING ((public.misty_rls_is_service() OR (from_user_id = public.misty_rls_user_id()) OR (to_user_id = public.misty_rls_user_id()) OR ((to_team_id IS NOT NULL) AND public.misty_sees_team(to_team_id, public.misty_rls_user_id()))))
    WITH CHECK (public.misty_rls_is_service());

-- Whether a Space member can view and participate in a shared workspace.
-- +goose StatementBegin
CREATE FUNCTION public.misty_sees_shared_workspace(candidate_workspace_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (
        SELECT 1
        FROM space_shared_workspaces w
        JOIN space_members sm ON sm.space_id = w.space_id AND sm.user_id = candidate_user_id
        JOIN spaces s ON s.id = w.space_id AND s.lifecycle_state = 'active'
        WHERE w.id = candidate_workspace_id
          AND (
              w.access_scope = 'space'
              OR w.created_by = candidate_user_id
              OR (w.owner_team_id IS NOT NULL AND EXISTS (
                  SELECT 1 FROM space_team_members tm
                  WHERE tm.team_id = w.owner_team_id AND tm.user_id = candidate_user_id
              ))
              OR EXISTS (
                  SELECT 1 FROM space_shared_workspace_members wm
                  WHERE wm.workspace_id = w.id AND wm.user_id = candidate_user_id
              )
              OR EXISTS (
                  SELECT 1 FROM space_shared_workspace_teams wt
                  JOIN space_team_members tm ON tm.team_id = wt.team_id AND tm.user_id = candidate_user_id
                  WHERE wt.workspace_id = w.id
              )
          )
    )
$$;
-- +goose StatementEnd

-- +goose Down

DROP FUNCTION IF EXISTS public.misty_sees_shared_workspace(text, text);
DROP TABLE IF EXISTS public.space_shared_workspace_transfers;
DROP TABLE IF EXISTS public.space_shared_workspace_invites;
DROP TABLE IF EXISTS public.space_shared_workspace_teams;
DROP TABLE IF EXISTS public.space_shared_workspace_members;
DROP INDEX IF EXISTS public.space_shared_workspaces_owner_team_idx;
ALTER TABLE public.space_shared_workspaces
    DROP CONSTRAINT IF EXISTS space_shared_workspaces_owner_team_fkey,
    DROP CONSTRAINT IF EXISTS space_shared_workspaces_access_scope_check,
    DROP COLUMN IF EXISTS owner_team_id,
    DROP COLUMN IF EXISTS access_scope;
