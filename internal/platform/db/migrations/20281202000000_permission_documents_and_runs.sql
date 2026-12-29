-- +goose Up

-- What agents may do on each page: one document per page of a Space, and the owner's own, which only makes a Space's
-- stricter on the pages Spaces have. A page nobody changed has no row, and follows Misty's defaults.
CREATE TABLE public.space_permission_documents (
    space_id text NOT NULL,
    page text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    rules jsonb NOT NULL,
    updated_by text,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_permission_documents_pkey PRIMARY KEY (space_id, page),
    CONSTRAINT space_permission_documents_page_check CHECK ((page = ANY (ARRAY['social'::text, 'tasks'::text, 'library'::text, 'work'::text]))),
    CONSTRAINT space_permission_documents_rules_check CHECK (((jsonb_typeof(rules) = 'object'::text) AND (octet_length((rules)::text) <= 131072))),
    CONSTRAINT space_permission_documents_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_permission_documents_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_permission_documents_updated_by_idx ON public.space_permission_documents USING btree (updated_by) WHERE (updated_by IS NOT NULL);
ALTER TABLE public.space_permission_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_permission_documents FORCE ROW LEVEL SECURITY;
CREATE POLICY space_permission_documents_service ON public.space_permission_documents
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- The owner's device signs these, so a computer can tell what the owner set from what someone put in the database.
CREATE TABLE public.owner_permission_documents (
    owner_user_id text NOT NULL,
    page text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    rules jsonb NOT NULL,
    signature text NOT NULL,
    signed_by_device_id text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_permission_documents_pkey PRIMARY KEY (owner_user_id, page),
    CONSTRAINT owner_permission_documents_rules_check CHECK (((jsonb_typeof(rules) = 'object'::text) AND (octet_length((rules)::text) <= 131072))),
    CONSTRAINT owner_permission_documents_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
ALTER TABLE public.owner_permission_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_permission_documents FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_permission_documents_service ON public.owner_permission_documents
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- One agent turn or Bot job. A run another one started has the same root, and shares its limits, its Stop and what they
-- have read. space_ids is NULL for every Space the owner is in.
CREATE TABLE public.owner_runs (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    device_id text NOT NULL,
    kind text NOT NULL,
    bot_id text DEFAULT ''::text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    session_id text DEFAULT ''::text NOT NULL,
    parent_run_id text DEFAULT ''::text NOT NULL,
    root_run_id text NOT NULL,
    depth smallint DEFAULT 0 NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'running'::text NOT NULL,
    space_ids text[],
    minutes_limit integer DEFAULT 0 NOT NULL,
    cents_limit integer DEFAULT 0 NOT NULL,
    seconds_used integer DEFAULT 0 NOT NULL,
    cents_used integer DEFAULT 0 NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    -- Set on every run of a family when someone stops it, finished ones too, so none of them can start more.
    stopped_at timestamp with time zone,
    CONSTRAINT owner_runs_pkey PRIMARY KEY (id),
    CONSTRAINT owner_runs_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_runs_kind_check CHECK ((kind = ANY (ARRAY['agent'::text, 'bot'::text]))),
    CONSTRAINT owner_runs_state_check CHECK ((state = ANY (ARRAY['running'::text, 'done'::text, 'failed'::text, 'stopped'::text]))),
    CONSTRAINT owner_runs_depth_check CHECK (((depth >= 0) AND (depth <= 2))),
    CONSTRAINT owner_runs_title_check CHECK ((char_length(title) <= 200)),
    CONSTRAINT owner_runs_limits_check CHECK (((minutes_limit >= 0) AND (cents_limit >= 0) AND (seconds_used >= 0) AND (cents_used >= 0))),
    CONSTRAINT owner_runs_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX owner_runs_root_idx ON public.owner_runs USING btree (root_run_id);
CREATE INDEX owner_runs_owner_idx ON public.owner_runs USING btree (owner_user_id, started_at DESC);
CREATE INDEX owner_runs_active_idx ON public.owner_runs USING btree (owner_user_id) WHERE (state = 'running'::text);
CREATE INDEX owner_runs_job_idx ON public.owner_runs USING btree (job_id) WHERE (job_id <> ''::text);
ALTER TABLE public.owner_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_runs_service ON public.owner_runs
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- A pass now belongs to a run in place of a Bot's job. Passes last two hours at most, so the old ones are let go.
DROP TABLE public.owner_bot_run_passes;
CREATE TABLE public.owner_run_passes (
    token_hash text NOT NULL,
    owner_user_id text NOT NULL,
    run_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_run_passes_pkey PRIMARY KEY (token_hash),
    CONSTRAINT owner_run_passes_run_fkey FOREIGN KEY (run_id) REFERENCES public.owner_runs(id) ON DELETE CASCADE,
    CONSTRAINT owner_run_passes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX owner_run_passes_run_idx ON public.owner_run_passes USING btree (run_id) WHERE (revoked_at IS NULL);
ALTER TABLE public.owner_run_passes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_run_passes FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_run_passes_service ON public.owner_run_passes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- Which version of which document each run has read.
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

-- What a run's family has read. It is kept for all of them together, so a run can't pass on what it read to another one
-- that never read it. space_id is empty for what only the owner has.
CREATE TABLE public.owner_run_sources (
    root_run_id text NOT NULL,
    space_id text DEFAULT ''::text NOT NULL,
    page text NOT NULL,
    place text DEFAULT ''::text NOT NULL,
    private boolean DEFAULT false NOT NULL,
    first_read_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_run_sources_pkey PRIMARY KEY (root_run_id, space_id, page, place),
    CONSTRAINT owner_run_sources_run_fkey FOREIGN KEY (root_run_id) REFERENCES public.owner_runs(id) ON DELETE CASCADE
);
ALTER TABLE public.owner_run_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_run_sources FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_run_sources_service ON public.owner_run_sources
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- What agents changed in the last hour, for the hourly limit.
CREATE TABLE public.owner_run_changes (
    id bigint GENERATED ALWAYS AS IDENTITY,
    owner_user_id text NOT NULL,
    space_id text DEFAULT ''::text NOT NULL,
    page text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_run_changes_pkey PRIMARY KEY (id),
    CONSTRAINT owner_run_changes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX owner_run_changes_recent_idx ON public.owner_run_changes USING btree (owner_user_id, space_id, page, created_at);
ALTER TABLE public.owner_run_changes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_run_changes FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_run_changes_service ON public.owner_run_changes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- Any agent can ask now, not only a Bot in a job.
ALTER TABLE public.owner_bot_questions
    DROP CONSTRAINT owner_bot_questions_bot_fkey,
    DROP CONSTRAINT owner_bot_questions_job_fkey,
    ALTER COLUMN bot_id SET DEFAULT ''::text,
    ALTER COLUMN job_id SET DEFAULT ''::text,
    ADD COLUMN run_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN session_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN page text DEFAULT ''::text NOT NULL,
    ADD COLUMN rule text DEFAULT ''::text NOT NULL,
    ADD COLUMN space_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    ADD COLUMN kind text DEFAULT 'approval'::text NOT NULL,
    ADD COLUMN used_at timestamp with time zone,
    ADD CONSTRAINT owner_bot_questions_sources_check CHECK ((jsonb_typeof(sources) = 'array'::text)),
    ADD CONSTRAINT owner_bot_questions_kind_check CHECK ((kind = ANY (ARRAY['approval'::text, 'sign_in'::text, 'choice'::text])));
UPDATE public.owner_bot_questions SET run_id = job_id;
CREATE INDEX owner_bot_questions_run_idx ON public.owner_bot_questions USING btree (run_id) WHERE (run_id <> ''::text);

-- One lead Bot for each person. Deleted ones count, so a deleted lead stays gone.
ALTER TABLE public.owner_bots ADD COLUMN is_lead boolean DEFAULT false NOT NULL;
CREATE UNIQUE INDEX owner_bots_one_lead_uidx ON public.owner_bots USING btree (owner_user_id) WHERE is_lead;

-- What a person and one of their Bots talk about, one row for each subject. Its id is also the session of its turns and
-- its queue. The one chat a Bot had becomes its first conversation, and an empty title is filled by the next message.
CREATE TABLE public.owner_bot_conversations (
    owner_user_id text NOT NULL,
    id text NOT NULL,
    bot_id text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    last_text text DEFAULT ''::text NOT NULL,
    last_from text DEFAULT 'you'::text NOT NULL,
    last_at timestamp with time zone DEFAULT now() NOT NULL,
    read_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    archived_at timestamp with time zone,
    CONSTRAINT owner_bot_conversations_pkey PRIMARY KEY (owner_user_id, id),
    CONSTRAINT owner_bot_conversations_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_bot_conversations_from_check CHECK ((last_from = ANY (ARRAY['you'::text, 'bot'::text]))),
    CONSTRAINT owner_bot_conversations_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_conversations_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX owner_bot_conversations_bot_idx ON public.owner_bot_conversations USING btree (bot_id);
ALTER TABLE public.owner_bot_conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_conversations FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_conversations_service ON public.owner_bot_conversations
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
INSERT INTO public.owner_bot_conversations(owner_user_id, id, bot_id, last_at, read_at, created_at)
    SELECT owner_user_id, thread_id, id, updated_at, now(), created_at FROM public.owner_bots
    WHERE char_length(thread_id) BETWEEN 1 AND 128 ORDER BY created_at, id
    ON CONFLICT DO NOTHING;

-- When the owner saw that a job ended. What ended before now was seen.
ALTER TABLE public.owner_bot_jobs ADD COLUMN seen_at timestamp with time zone;
UPDATE public.owner_bot_jobs SET seen_at = now() WHERE state NOT IN ('queued', 'running', 'waiting');
CREATE INDEX owner_bot_jobs_session_idx ON public.owner_bot_jobs USING btree (owner_user_id, session_id, created_at DESC);
CREATE INDEX owner_bot_jobs_unseen_idx ON public.owner_bot_jobs USING btree (owner_user_id, finished_at DESC) WHERE (seen_at IS NULL);

-- The Bot that started a chat's agent, when one did.
ALTER TABLE public.owner_agent_sessions ADD COLUMN started_by jsonb;
ALTER TABLE public.owner_workspace_threads ADD COLUMN started_by jsonb;

-- A Bot does one job at a time in each conversation, on its one computer.
DROP INDEX public.owner_queued_one_taken_per_bot_uidx;
CREATE UNIQUE INDEX owner_queued_one_taken_per_session_uidx ON public.owner_queued_messages USING btree (owner_user_id, session_id)
    WHERE ((state = 'taken'::text) AND (bot_id IS NOT NULL));
UPDATE public.owner_queued_messages q SET state = 'refused', refusal = 'This Bot lives on another computer now.'
    FROM public.owner_bots b
    WHERE b.id = q.bot_id AND q.op = 'bot.message' AND q.state = 'waiting' AND q.target_device_id <> COALESCE(b.default_device_id, '');

-- Whoever can remove members can say what agents may do. Never the role everyone has.
UPDATE public.space_roles SET permissions = array_append(permissions, 'agent_rules.manage')
    WHERE 'members.remove' = ANY(permissions) AND NOT is_default AND NOT ('agent_rules.manage' = ANY(permissions));

-- One request made with an agent's pass can't see the channels, teams and pages its owner's documents hold back. The
-- request sets both settings for its own transaction. They never hide anything from anyone else.
-- +goose StatementBegin
CREATE FUNCTION public.misty_run_hides(place_kind text, place_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT CASE WHEN candidate_user_id = NULLIF(current_setting('app.run_owner', true), '')
        THEN COALESCE(COALESCE(NULLIF(current_setting('app.run_hidden', true), ''), '[]')::jsonb ? (place_kind || ':' || place_id), false)
        ELSE false END
$$;
-- +goose StatementEnd

-- Whether everyone in the Space can open a place. What an agent reads anywhere else is private to its owner.
-- +goose StatementBegin
CREATE FUNCTION public.misty_open_place(place_kind text, candidate_place_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT CASE place_kind
        WHEN 'channel' THEN EXISTS (SELECT 1 FROM space_conversations c
            JOIN space_roles r ON r.space_id = c.space_id AND r.is_default
            WHERE c.id = candidate_place_id AND c.audience = 'space' AND r.permissions && ARRAY['messages.read', 'administrator']
              AND NOT EXISTS (SELECT 1 FROM space_conversation_overwrites o
                  WHERE o.conversation_id = c.id AND 'messages.read' = ANY(o.deny)))
        WHEN 'team' THEN EXISTS (SELECT 1 FROM space_teams t WHERE t.id = candidate_place_id AND NOT t.private)
        WHEN 'page' THEN EXISTS (SELECT 1 FROM space_artifacts a
            LEFT JOIN space_artifacts p ON p.id = a.page_id
            LEFT JOIN space_artifacts n ON n.id = COALESCE(p.notebook_id, a.notebook_id)
            WHERE a.id = candidate_place_id AND COALESCE(p.shared, a.shared) AND COALESCE(n.shared, true))
        ELSE place_kind = 'workspace' END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_can_read_space_conversation(candidate_conversation_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
DECLARE
    conversation record;
    member_role text;
    everyone_role_id uuid;
    held_role_ids uuid[];
    is_administrator boolean;
    base_read boolean;
BEGIN
    IF candidate_conversation_id IS NULL OR candidate_user_id IS NULL THEN
        RETURN false;
    END IF;
    IF misty_run_hides('channel', candidate_conversation_id, candidate_user_id) THEN
        RETURN false;
    END IF;
    SELECT c.space_id, c.audience INTO conversation
      FROM space_conversations c JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
     WHERE c.id = candidate_conversation_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    SELECT sm.role INTO member_role FROM space_members sm
     WHERE sm.space_id = conversation.space_id AND sm.user_id = candidate_user_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM spaces s WHERE s.id = conversation.space_id AND s.require_second_factor)
       AND NOT EXISTS (SELECT 1 FROM account_second_factors f
                        WHERE f.user_id = candidate_user_id AND f.confirmed_at IS NOT NULL) THEN
        RETURN false;
    END IF;
    SELECT r.id INTO everyone_role_id FROM space_roles r
     WHERE r.space_id = conversation.space_id AND r.is_default;
    SELECT COALESCE(array_agg(r.id), '{}'::uuid[]),
           COALESCE(bool_or('administrator' = ANY(r.permissions)), false),
           COALESCE(bool_or('messages.read' = ANY(r.permissions)), false) OR everyone_role_id IS NULL
      INTO held_role_ids, is_administrator, base_read
      FROM space_roles r
     WHERE r.space_id = conversation.space_id AND (r.is_default OR EXISTS (
         SELECT 1 FROM space_member_roles mr
          WHERE mr.space_id = r.space_id AND mr.user_id = candidate_user_id AND mr.role_id = r.id));
    IF conversation.audience <> 'space' THEN
        RETURN (member_role = 'owner' OR is_administrator OR base_read) AND EXISTS (
            SELECT 1 FROM space_conversation_members cm
             WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id);
    END IF;
    IF member_role = 'owner' OR is_administrator THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    RETURN base_read;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_sees_team(candidate_team_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT NOT misty_run_hides('team', candidate_team_id, candidate_user_id) AND EXISTS (SELECT 1 FROM space_teams t
        JOIN space_members s ON s.space_id = t.space_id AND s.user_id = candidate_user_id
        WHERE t.id = candidate_team_id AND (NOT t.private OR EXISTS (
            SELECT 1 FROM space_team_members m WHERE m.team_id = t.id AND m.user_id = candidate_user_id)))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_sees_artifact(candidate_artifact_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (SELECT 1 FROM space_artifacts a
        JOIN space_members s ON s.space_id = a.space_id AND s.user_id = candidate_user_id
        LEFT JOIN space_artifacts p ON p.id = a.page_id
        LEFT JOIN space_artifacts n ON n.id = COALESCE(p.notebook_id, a.notebook_id)
        WHERE a.id = candidate_artifact_id
          AND NOT (misty_run_hides('page', a.id, candidate_user_id) OR misty_run_hides('page', p.id, candidate_user_id)
            OR misty_run_hides('page', n.id, candidate_user_id))
          AND (COALESCE(p.created_by, a.created_by) = candidate_user_id
            OR (COALESCE(p.shared, a.shared) AND COALESCE(n.shared, true))))
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_sees_artifact(candidate_artifact_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (SELECT 1 FROM space_artifacts a
        JOIN space_members s ON s.space_id = a.space_id AND s.user_id = candidate_user_id
        LEFT JOIN space_artifacts p ON p.id = a.page_id
        LEFT JOIN space_artifacts n ON n.id = COALESCE(p.notebook_id, a.notebook_id)
        WHERE a.id = candidate_artifact_id
          AND (COALESCE(p.created_by, a.created_by) = candidate_user_id
            OR (COALESCE(p.shared, a.shared) AND COALESCE(n.shared, true))))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_sees_team(candidate_team_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (SELECT 1 FROM space_teams t
        JOIN space_members s ON s.space_id = t.space_id AND s.user_id = candidate_user_id
        WHERE t.id = candidate_team_id AND (NOT t.private OR EXISTS (
            SELECT 1 FROM space_team_members m WHERE m.team_id = t.id AND m.user_id = candidate_user_id)))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_can_read_space_conversation(candidate_conversation_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
DECLARE
    conversation record;
    member_role text;
    everyone_role_id uuid;
    held_role_ids uuid[];
    is_administrator boolean;
    base_read boolean;
BEGIN
    IF candidate_conversation_id IS NULL OR candidate_user_id IS NULL THEN
        RETURN false;
    END IF;
    SELECT c.space_id, c.audience INTO conversation
      FROM space_conversations c JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
     WHERE c.id = candidate_conversation_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    SELECT sm.role INTO member_role FROM space_members sm
     WHERE sm.space_id = conversation.space_id AND sm.user_id = candidate_user_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM spaces s WHERE s.id = conversation.space_id AND s.require_second_factor)
       AND NOT EXISTS (SELECT 1 FROM account_second_factors f
                        WHERE f.user_id = candidate_user_id AND f.confirmed_at IS NOT NULL) THEN
        RETURN false;
    END IF;
    SELECT r.id INTO everyone_role_id FROM space_roles r
     WHERE r.space_id = conversation.space_id AND r.is_default;
    SELECT COALESCE(array_agg(r.id), '{}'::uuid[]),
           COALESCE(bool_or('administrator' = ANY(r.permissions)), false),
           COALESCE(bool_or('messages.read' = ANY(r.permissions)), false) OR everyone_role_id IS NULL
      INTO held_role_ids, is_administrator, base_read
      FROM space_roles r
     WHERE r.space_id = conversation.space_id AND (r.is_default OR EXISTS (
         SELECT 1 FROM space_member_roles mr
          WHERE mr.space_id = r.space_id AND mr.user_id = candidate_user_id AND mr.role_id = r.id));
    IF conversation.audience <> 'space' THEN
        RETURN (member_role = 'owner' OR is_administrator OR base_read) AND EXISTS (
            SELECT 1 FROM space_conversation_members cm
             WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id);
    END IF;
    IF member_role = 'owner' OR is_administrator THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    RETURN base_read;
END $$;
-- +goose StatementEnd

DROP INDEX IF EXISTS public.owner_queued_one_taken_per_session_uidx;
UPDATE public.owner_queued_messages SET state = 'waiting' WHERE state = 'taken' AND bot_id IS NOT NULL;
CREATE UNIQUE INDEX owner_queued_one_taken_per_bot_uidx ON public.owner_queued_messages USING btree (owner_user_id, bot_id)
    WHERE ((state = 'taken'::text) AND (bot_id IS NOT NULL));
ALTER TABLE public.owner_workspace_threads DROP COLUMN IF EXISTS started_by;
ALTER TABLE public.owner_agent_sessions DROP COLUMN IF EXISTS started_by;
DROP INDEX IF EXISTS public.owner_bot_jobs_unseen_idx;
DROP INDEX IF EXISTS public.owner_bot_jobs_session_idx;
ALTER TABLE public.owner_bot_jobs DROP COLUMN IF EXISTS seen_at;
DROP TABLE IF EXISTS public.owner_bot_conversations;
DROP INDEX IF EXISTS public.owner_bots_one_lead_uidx;
ALTER TABLE public.owner_bots DROP COLUMN IF EXISTS is_lead;
DROP FUNCTION IF EXISTS public.misty_open_place(text, text);
DROP FUNCTION IF EXISTS public.misty_run_hides(text, text, text);
UPDATE public.space_roles SET permissions = array_remove(permissions, 'agent_rules.manage') WHERE 'agent_rules.manage' = ANY(permissions);
DELETE FROM public.owner_bot_questions q WHERE NOT EXISTS (SELECT 1 FROM public.owner_bot_jobs j WHERE j.id = q.job_id)
    OR NOT EXISTS (SELECT 1 FROM public.owner_bots b WHERE b.id = q.bot_id);
DROP INDEX IF EXISTS public.owner_bot_questions_run_idx;
ALTER TABLE public.owner_bot_questions
    DROP COLUMN IF EXISTS used_at,
    DROP COLUMN IF EXISTS kind,
    DROP COLUMN IF EXISTS sources,
    DROP COLUMN IF EXISTS space_id,
    DROP COLUMN IF EXISTS rule,
    DROP COLUMN IF EXISTS page,
    DROP COLUMN IF EXISTS session_id,
    DROP COLUMN IF EXISTS run_id,
    ALTER COLUMN bot_id DROP DEFAULT,
    ALTER COLUMN job_id DROP DEFAULT,
    ADD CONSTRAINT owner_bot_questions_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    ADD CONSTRAINT owner_bot_questions_job_fkey FOREIGN KEY (job_id) REFERENCES public.owner_bot_jobs(id) ON DELETE CASCADE;
DROP TABLE IF EXISTS public.owner_run_changes;
DROP TABLE IF EXISTS public.owner_run_sources;
DROP TABLE IF EXISTS public.owner_run_documents;
DROP TABLE IF EXISTS public.owner_run_passes;
CREATE TABLE public.owner_bot_run_passes (
    token_hash text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    job_id text NOT NULL,
    device_id text NOT NULL,
    capabilities jsonb DEFAULT '[]'::jsonb NOT NULL,
    allowed_space_ids text[] DEFAULT '{}'::text[] NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_run_passes_pkey PRIMARY KEY (token_hash),
    CONSTRAINT owner_bot_run_passes_caps_check CHECK ((jsonb_typeof(capabilities) = 'array'::text)),
    CONSTRAINT owner_bot_run_passes_bot_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_run_passes_job_fkey FOREIGN KEY (job_id) REFERENCES public.owner_bot_jobs(id) ON DELETE CASCADE,
    CONSTRAINT owner_bot_run_passes_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
ALTER TABLE public.owner_bot_run_passes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_bot_run_passes FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_bot_run_passes_service ON public.owner_bot_run_passes
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
CREATE INDEX owner_bot_run_passes_job_idx ON public.owner_bot_run_passes USING btree (job_id) WHERE (revoked_at IS NULL);
DROP TABLE IF EXISTS public.owner_runs;
DROP TABLE IF EXISTS public.owner_permission_documents;
DROP TABLE IF EXISTS public.space_permission_documents;
