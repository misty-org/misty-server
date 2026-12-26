-- +goose Up

-- What a Space called a project had a key, numbered tasks, columns, fields, templates and members of its own. That is a
-- team. It becomes one with its ID, its key and its tasks as they were, and a project becomes a piece of work that one or
-- more teams share.
ALTER TABLE public.space_projects RENAME TO space_teams;
ALTER TABLE public.project_members RENAME TO space_team_members;
ALTER TABLE public.space_project_setups RENAME TO space_team_setups;
ALTER TABLE public.space_project_columns RENAME TO space_team_columns;
ALTER TABLE public.space_project_fields RENAME TO space_team_fields;

ALTER TABLE public.space_team_members RENAME COLUMN project_id TO team_id;
ALTER TABLE public.space_team_setups RENAME COLUMN project_id TO team_id;
ALTER TABLE public.space_team_columns RENAME COLUMN project_id TO team_id;
ALTER TABLE public.space_team_fields RENAME COLUMN project_id TO team_id;
ALTER TABLE public.space_task_templates RENAME COLUMN project_id TO team_id;
ALTER TABLE public.space_tasks RENAME COLUMN project_id TO team_id;

-- The names of their constraints, indexes and policies follow, so that the new projects can have the old ones.
-- +goose StatementBegin
DO $$
DECLARE
    item record;
    renamed text;
BEGIN
    FOR item IN SELECT c.conname AS name, t.relname AS tbl FROM pg_constraint c JOIN pg_class t ON t.oid = c.conrelid
        WHERE t.relnamespace = 'public'::regnamespace AND c.conname LIKE '%project%'
          AND t.relname IN ('space_teams', 'space_team_members', 'space_team_setups', 'space_team_columns', 'space_team_fields', 'space_task_templates', 'space_tasks')
    LOOP
        renamed := replace(replace(replace(item.name, 'project_members', 'space_team_members'), 'space_project', 'space_team'), 'project_id', 'team_id');
        EXECUTE format('ALTER TABLE public.%I RENAME CONSTRAINT %I TO %I', item.tbl, item.name, renamed);
    END LOOP;
    FOR item IN SELECT i.relname AS name FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid
        WHERE t.relnamespace = 'public'::regnamespace AND i.relname LIKE '%project%'
          AND t.relname IN ('space_teams', 'space_team_members', 'space_team_setups', 'space_team_columns', 'space_team_fields', 'space_task_templates', 'space_tasks')
    LOOP
        renamed := replace(replace(replace(item.name, 'project_members', 'space_team_members'), 'space_project', 'space_team'), 'project', 'team');
        EXECUTE format('ALTER INDEX public.%I RENAME TO %I', item.name, renamed);
    END LOOP;
    FOR item IN SELECT policyname AS name, tablename AS tbl FROM pg_policies
        WHERE schemaname = 'public' AND policyname LIKE '%project%'
          AND tablename IN ('space_teams', 'space_team_members', 'space_team_setups', 'space_team_columns', 'space_team_fields')
    LOOP
        renamed := replace(replace(item.name, 'project_members', 'space_team_members'), 'space_project', 'space_team');
        EXECUTE format('ALTER POLICY %I ON public.%I RENAME TO %I', item.name, item.tbl, renamed);
    END LOOP;
END $$;
-- +goose StatementEnd

-- Everyone in the Space sees an open team and may join it. A private one shows only to its members, as every team did
-- until now, so the ones there are stay private.
ALTER TABLE public.space_teams ADD COLUMN private boolean DEFAULT false NOT NULL;
UPDATE public.space_teams SET private = true;
-- The team a Space starts with. Whoever joins the Space joins it.
ALTER TABLE public.space_teams ADD COLUMN is_default boolean DEFAULT false NOT NULL;
CREATE UNIQUE INDEX space_teams_default ON public.space_teams USING btree (space_id) WHERE is_default;

ALTER TABLE public.space_team_setups ADD COLUMN tone smallint DEFAULT 0 NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN triage boolean DEFAULT false NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN estimates text DEFAULT ''::text NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN cycle_weeks smallint DEFAULT 0 NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN cycle_weekday smallint DEFAULT 1 NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN time_zone text DEFAULT ''::text NOT NULL;
ALTER TABLE public.space_team_setups ADD CONSTRAINT space_team_setups_tone_check CHECK (((tone >= 0) AND (tone <= 7)));
ALTER TABLE public.space_team_setups ADD CONSTRAINT space_team_setups_estimates_check CHECK ((estimates = ANY (ARRAY[''::text, 'points'::text, 'linear'::text, 'sizes'::text])));
ALTER TABLE public.space_team_setups ADD CONSTRAINT space_team_setups_cycle_weeks_check CHECK (((cycle_weeks >= 0) AND (cycle_weeks <= 8)));
ALTER TABLE public.space_team_setups ADD CONSTRAINT space_team_setups_cycle_weekday_check CHECK (((cycle_weekday >= 0) AND (cycle_weekday <= 6)));
ALTER TABLE public.space_team_setups ADD CONSTRAINT space_team_setups_time_zone_check CHECK ((char_length(time_zone) <= 64));

UPDATE public.space_roles SET permissions = array_replace(permissions, 'projects.create', 'teams.create') WHERE 'projects.create' = ANY(permissions);

-- +goose StatementBegin
CREATE FUNCTION public.misty_sees_team(candidate_team_id text, candidate_user_id text) RETURNS boolean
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

DROP POLICY space_team_members_read ON public.space_team_members;
CREATE POLICY space_team_members_read ON public.space_team_members USING ((public.misty_rls_is_service() OR public.misty_sees_team(team_id, public.misty_rls_user_id()) OR (user_id = public.misty_rls_user_id()))) WITH CHECK (public.misty_rls_is_service());
DROP FUNCTION public.misty_is_project_member(text);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_space_member_left() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    DELETE FROM space_team_members WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    UPDATE space_team_members tm SET role = 'admin'
    FROM (SELECT DISTINCT ON (m.team_id) m.team_id, m.user_id FROM space_team_members m
          WHERE m.space_id = OLD.space_id AND NOT EXISTS (
              SELECT 1 FROM space_team_members a WHERE a.team_id = m.team_id AND a.role = 'admin')
          ORDER BY m.team_id, m.created_at, m.user_id) heir
    WHERE tm.team_id = heir.team_id AND tm.user_id = heir.user_id;
    DELETE FROM space_join_requests WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_member_joins_default_team() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
BEGIN
    INSERT INTO space_team_members(team_id, space_id, user_id)
        SELECT t.id, t.space_id, NEW.user_id FROM space_teams t WHERE t.space_id = NEW.space_id AND t.is_default
        ON CONFLICT DO NOTHING;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_members_join_default_team AFTER INSERT ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.misty_space_member_joins_default_team();

-- A Space that never had a project gets its first team, named after it.
INSERT INTO public.space_teams(id, space_id, name, key, created_by_user_id, is_default)
    SELECT 'space_team_' || gen_random_uuid(), s.id, left(s.name, 80),
        CASE WHEN length(letters.word) >= 2 THEN left(letters.word, 3) ELSE 'TSK' END, s.owner_user_id, true
    FROM public.spaces s, LATERAL (SELECT upper(regexp_replace(s.name, '[^A-Za-z]', '', 'g')) AS word) letters
    WHERE NOT EXISTS (SELECT 1 FROM public.space_teams t WHERE t.space_id = s.id) AND char_length(btrim(s.name)) > 0;
INSERT INTO public.space_team_members(team_id, space_id, user_id, role)
    SELECT t.id, t.space_id, m.user_id, CASE WHEN m.user_id = s.owner_user_id THEN 'admin' ELSE 'member' END
    FROM public.space_teams t JOIN public.spaces s ON s.id = t.space_id JOIN public.space_members m ON m.space_id = t.space_id
    WHERE t.is_default ON CONFLICT DO NOTHING;

CREATE TABLE public.space_projects (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    summary text DEFAULT ''::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    icon text DEFAULT ''::text NOT NULL,
    tone smallint DEFAULT 0 NOT NULL,
    status text DEFAULT 'backlog'::text NOT NULL,
    priority text DEFAULT 'none'::text NOT NULL,
    lead_user_id text,
    start_on date,
    target_on date,
    "position" integer DEFAULT 0 NOT NULL,
    created_by_user_id text,
    revision bigint DEFAULT 1 NOT NULL,
    completed_at timestamp with time zone,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_projects_pkey PRIMARY KEY (id),
    CONSTRAINT space_projects_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_projects_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT space_projects_summary_check CHECK ((char_length(summary) <= 255)),
    CONSTRAINT space_projects_description_check CHECK ((char_length(description) <= 20000)),
    CONSTRAINT space_projects_icon_check CHECK ((char_length(icon) <= 40)),
    CONSTRAINT space_projects_tone_check CHECK (((tone >= 0) AND (tone <= 7))),
    CONSTRAINT space_projects_status_check CHECK ((status = ANY (ARRAY['backlog'::text, 'planned'::text, 'in_progress'::text, 'completed'::text, 'canceled'::text]))),
    CONSTRAINT space_projects_priority_check CHECK ((priority = ANY (ARRAY['none'::text, 'low'::text, 'medium'::text, 'high'::text, 'urgent'::text]))),
    CONSTRAINT space_projects_dates_check CHECK (((start_on IS NULL) OR (target_on IS NULL) OR (start_on <= target_on))),
    CONSTRAINT space_projects_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_projects_lead_user_id_fkey FOREIGN KEY (lead_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_projects_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_projects_order ON public.space_projects USING btree (space_id, "position", created_at);
CREATE INDEX space_projects_lead ON public.space_projects USING btree (lead_user_id) WHERE (lead_user_id IS NOT NULL);
CREATE INDEX space_projects_creator ON public.space_projects USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE TABLE public.space_project_teams (
    project_id text NOT NULL,
    team_id text NOT NULL,
    space_id text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_project_teams_pkey PRIMARY KEY (project_id, team_id),
    CONSTRAINT space_project_teams_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_project_teams_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE,
    CONSTRAINT space_project_teams_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_project_teams_team ON public.space_project_teams USING btree (team_id);
CREATE INDEX space_project_teams_space ON public.space_project_teams USING btree (space_id);

CREATE TABLE public.space_project_people (
    project_id text NOT NULL,
    user_id text NOT NULL,
    space_id text NOT NULL,
    CONSTRAINT space_project_people_pkey PRIMARY KEY (project_id, user_id),
    CONSTRAINT space_project_people_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_project_people_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_project_people_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
-- Someone sees a project when they see one of its teams.
-- +goose StatementBegin
CREATE FUNCTION public.misty_sees_project(candidate_project_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (SELECT 1 FROM space_project_teams t
        WHERE t.project_id = candidate_project_id AND misty_sees_team(t.team_id, candidate_user_id))
$$;
-- +goose StatementEnd
CREATE INDEX space_project_people_user ON public.space_project_people USING btree (user_id, space_id);

CREATE TABLE public.space_project_milestones (
    id text NOT NULL,
    project_id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    target_on date,
    "position" integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_project_milestones_pkey PRIMARY KEY (id),
    CONSTRAINT space_project_milestones_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_project_milestones_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT space_project_milestones_description_check CHECK ((char_length(description) <= 2000)),
    CONSTRAINT space_project_milestones_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_project_milestones_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_project_milestones_project ON public.space_project_milestones USING btree (project_id, "position");
CREATE INDEX space_project_milestones_space ON public.space_project_milestones USING btree (space_id);

CREATE TABLE public.space_project_updates (
    id text NOT NULL,
    project_id text NOT NULL,
    space_id text NOT NULL,
    author_user_id text,
    health text NOT NULL,
    body text DEFAULT ''::text NOT NULL,
    edited_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_project_updates_pkey PRIMARY KEY (id),
    CONSTRAINT space_project_updates_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_project_updates_health_check CHECK ((health = ANY (ARRAY['on_track'::text, 'at_risk'::text, 'off_track'::text]))),
    CONSTRAINT space_project_updates_body_check CHECK ((char_length(body) <= 10000)),
    CONSTRAINT space_project_updates_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_project_updates_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_project_updates_author_user_id_fkey FOREIGN KEY (author_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_project_updates_project ON public.space_project_updates USING btree (project_id, created_at DESC);
CREATE INDEX space_project_updates_space ON public.space_project_updates USING btree (space_id, created_at DESC);
CREATE INDEX space_project_updates_author ON public.space_project_updates USING btree (author_user_id) WHERE (author_user_id IS NOT NULL);

-- Links pinned to a Space's home, to a team's home or to a project.
CREATE TABLE public.space_task_resources (
    id text NOT NULL,
    space_id text NOT NULL,
    team_id text,
    project_id text,
    url text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    created_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_resources_pkey PRIMARY KEY (id),
    CONSTRAINT space_task_resources_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_resources_place_check CHECK (((team_id IS NULL) OR (project_id IS NULL))),
    CONSTRAINT space_task_resources_url_check CHECK (((char_length(url) >= 1) AND (char_length(url) <= 2000))),
    CONSTRAINT space_task_resources_title_check CHECK ((char_length(title) <= 200)),
    CONSTRAINT space_task_resources_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_task_resources_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE,
    CONSTRAINT space_task_resources_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_task_resources_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX space_task_resources_space ON public.space_task_resources USING btree (space_id, "position");
CREATE INDEX space_task_resources_team ON public.space_task_resources USING btree (team_id) WHERE (team_id IS NOT NULL);
CREATE INDEX space_task_resources_project ON public.space_task_resources USING btree (project_id) WHERE (project_id IS NOT NULL);
CREATE INDEX space_task_resources_creator ON public.space_task_resources USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE TABLE public.space_team_cycles (
    id text NOT NULL,
    team_id text NOT NULL,
    space_id text NOT NULL,
    number integer NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    starts_on date NOT NULL,
    ends_on date NOT NULL,
    completed_at timestamp with time zone,
    -- How it stood when it ended. What was left then moved on to the next one.
    closed_tasks integer DEFAULT 0 NOT NULL,
    closed_done integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_team_cycles_pkey PRIMARY KEY (id),
    CONSTRAINT space_team_cycles_team_id_number_key UNIQUE (team_id, number),
    CONSTRAINT space_team_cycles_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_team_cycles_number_check CHECK ((number >= 1)),
    CONSTRAINT space_team_cycles_name_check CHECK ((char_length(name) <= 80)),
    CONSTRAINT space_team_cycles_dates_check CHECK ((starts_on <= ends_on)),
    CONSTRAINT space_team_cycles_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE,
    CONSTRAINT space_team_cycles_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_team_cycles_space ON public.space_team_cycles USING btree (space_id, starts_on);
CREATE INDEX space_team_cycles_open ON public.space_team_cycles USING btree (ends_on) WHERE (completed_at IS NULL);

ALTER TABLE public.space_tasks ADD COLUMN project_id text;
ALTER TABLE public.space_tasks ADD COLUMN milestone_id text;
ALTER TABLE public.space_tasks ADD COLUMN cycle_id text;
ALTER TABLE public.space_tasks ADD COLUMN estimate smallint;
-- The due date its person was last told of, so that they are told once.
ALTER TABLE public.space_tasks ADD COLUMN due_told_on date;
UPDATE public.space_tasks SET due_told_on = due_on WHERE due_on <= CURRENT_DATE;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE SET NULL;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_milestone_id_fkey FOREIGN KEY (milestone_id) REFERENCES public.space_project_milestones(id) ON DELETE SET NULL;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_cycle_id_fkey FOREIGN KEY (cycle_id) REFERENCES public.space_team_cycles(id) ON DELETE SET NULL;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_estimate_check CHECK (((estimate >= 0) AND (estimate <= 64)));
ALTER TABLE public.space_tasks DROP CONSTRAINT space_tasks_status_check;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_status_check CHECK ((status = ANY (ARRAY['triage'::text, 'backlog'::text, 'todo'::text, 'in_progress'::text, 'in_review'::text, 'done'::text, 'canceled'::text])));
CREATE INDEX space_tasks_project ON public.space_tasks USING btree (project_id) WHERE (project_id IS NOT NULL);
CREATE INDEX space_tasks_milestone ON public.space_tasks USING btree (milestone_id) WHERE (milestone_id IS NOT NULL);
CREATE INDEX space_tasks_cycle ON public.space_tasks USING btree (cycle_id) WHERE (cycle_id IS NOT NULL);

ALTER TABLE public.space_task_relations DROP CONSTRAINT space_task_relations_kind_check;
ALTER TABLE public.space_task_relations ADD CONSTRAINT space_task_relations_kind_check CHECK ((kind = ANY (ARRAY['blocks'::text, 'related'::text, 'duplicate'::text])));

-- A reply hangs on the comment it answers, and a thread can be resolved.
ALTER TABLE public.space_task_comments ADD COLUMN parent_id text;
ALTER TABLE public.space_task_comments ADD COLUMN resolved_at timestamp with time zone;
ALTER TABLE public.space_task_comments ADD COLUMN resolved_by_user_id text;
ALTER TABLE public.space_task_comments ADD CONSTRAINT space_task_comments_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES public.space_task_comments(id) ON DELETE CASCADE;
ALTER TABLE public.space_task_comments ADD CONSTRAINT space_task_comments_resolved_by_user_id_fkey FOREIGN KEY (resolved_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;
CREATE INDEX space_task_comments_parent ON public.space_task_comments USING btree (parent_id) WHERE (parent_id IS NOT NULL);
CREATE INDEX space_task_comments_resolver ON public.space_task_comments USING btree (resolved_by_user_id) WHERE (resolved_by_user_id IS NOT NULL);

CREATE TABLE public.space_task_comment_reactions (
    comment_id text NOT NULL,
    user_id text NOT NULL,
    space_id text NOT NULL,
    emoji text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_comment_reactions_pkey PRIMARY KEY (comment_id, user_id, emoji),
    CONSTRAINT space_task_comment_reactions_emoji_check CHECK (((char_length(emoji) >= 1) AND (char_length(emoji) <= 64))),
    CONSTRAINT space_task_comment_reactions_comment_id_fkey FOREIGN KEY (comment_id) REFERENCES public.space_task_comments(id) ON DELETE CASCADE,
    CONSTRAINT space_task_comment_reactions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_task_comment_reactions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_task_comment_reactions_user ON public.space_task_comment_reactions USING btree (user_id);
CREATE INDEX space_task_comment_reactions_space ON public.space_task_comment_reactions USING btree (space_id);

-- A saved view belongs to the Space, to a team or to a project. Only its owner sees it until they share it.
CREATE TABLE public.space_task_views (
    id text NOT NULL,
    space_id text NOT NULL,
    team_id text,
    project_id text,
    owner_user_id text NOT NULL,
    shared boolean DEFAULT false NOT NULL,
    kind text DEFAULT 'tasks'::text NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    icon text DEFAULT ''::text NOT NULL,
    tone smallint DEFAULT 0 NOT NULL,
    config jsonb DEFAULT '{}'::jsonb NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_views_pkey PRIMARY KEY (id),
    CONSTRAINT space_task_views_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_views_place_check CHECK (((team_id IS NULL) OR (project_id IS NULL))),
    CONSTRAINT space_task_views_kind_check CHECK ((kind = ANY (ARRAY['tasks'::text, 'projects'::text]))),
    CONSTRAINT space_task_views_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 60))),
    CONSTRAINT space_task_views_description_check CHECK ((char_length(description) <= 255)),
    CONSTRAINT space_task_views_icon_check CHECK ((char_length(icon) <= 40)),
    CONSTRAINT space_task_views_tone_check CHECK (((tone >= 0) AND (tone <= 7))),
    CONSTRAINT space_task_views_config_check CHECK ((octet_length(config::text) <= 32768)),
    CONSTRAINT space_task_views_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_task_views_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.space_teams(id) ON DELETE CASCADE,
    CONSTRAINT space_task_views_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE,
    CONSTRAINT space_task_views_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX space_task_views_space ON public.space_task_views USING btree (space_id, "position");
CREATE INDEX space_task_views_team ON public.space_task_views USING btree (team_id) WHERE (team_id IS NOT NULL);
CREATE INDEX space_task_views_project ON public.space_task_views USING btree (project_id) WHERE (project_id IS NOT NULL);
CREATE INDEX space_task_views_owner ON public.space_task_views USING btree (owner_user_id);

-- What someone keeps at the top of their own sidebar.
CREATE TABLE public.space_task_favorites (
    user_id text NOT NULL,
    space_id text NOT NULL,
    kind text NOT NULL,
    target_id text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_task_favorites_pkey PRIMARY KEY (user_id, space_id, kind, target_id),
    CONSTRAINT space_task_favorites_kind_check CHECK ((kind = ANY (ARRAY['task'::text, 'project'::text, 'view'::text, 'team'::text, 'cycle'::text, 'label'::text]))),
    CONSTRAINT space_task_favorites_target_id_check CHECK (((char_length(target_id) >= 1) AND (char_length(target_id) <= 128))),
    CONSTRAINT space_task_favorites_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_task_favorites_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_task_favorites_space ON public.space_task_favorites USING btree (space_id);

-- Who hears of a task. A row that is off remembers that someone chose not to.
CREATE TABLE public.space_task_subscriptions (
    task_id text NOT NULL,
    user_id text NOT NULL,
    space_id text NOT NULL,
    subscribed boolean DEFAULT true NOT NULL,
    CONSTRAINT space_task_subscriptions_pkey PRIMARY KEY (task_id, user_id),
    CONSTRAINT space_task_subscriptions_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE,
    CONSTRAINT space_task_subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_task_subscriptions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);
CREATE INDEX space_task_subscriptions_user ON public.space_task_subscriptions USING btree (user_id, space_id) WHERE subscribed;
CREATE INDEX space_task_subscriptions_space ON public.space_task_subscriptions USING btree (space_id);
INSERT INTO public.space_task_subscriptions(task_id, user_id, space_id)
    SELECT t.id, who.user_id, t.space_id FROM public.space_tasks t
    CROSS JOIN LATERAL (SELECT t.created_by_user_id AS user_id UNION SELECT t.assignee_user_id
        UNION SELECT c.author_user_id FROM public.space_task_comments c WHERE c.task_id = t.id) who
    WHERE who.user_id IS NOT NULL ON CONFLICT DO NOTHING;

-- One line for each task or project someone hears of, holding the newest thing that happened to it.
CREATE TABLE public.space_task_inbox (
    id text NOT NULL,
    user_id text NOT NULL,
    space_id text NOT NULL,
    task_id text,
    project_id text,
    kind text NOT NULL,
    actor_user_id text,
    data jsonb DEFAULT '{}'::jsonb NOT NULL,
    news integer DEFAULT 1 NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    read_at timestamp with time zone,
    snoozed_until timestamp with time zone,
    deleted_at timestamp with time zone,
    CONSTRAINT space_task_inbox_pkey PRIMARY KEY (id),
    CONSTRAINT space_task_inbox_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_inbox_about_check CHECK (((task_id IS NULL) <> (project_id IS NULL))),
    CONSTRAINT space_task_inbox_kind_check CHECK (((char_length(kind) >= 1) AND (char_length(kind) <= 40))),
    CONSTRAINT space_task_inbox_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_task_inbox_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_task_inbox_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_task_inbox_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE,
    CONSTRAINT space_task_inbox_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX space_task_inbox_task ON public.space_task_inbox USING btree (user_id, task_id) WHERE (task_id IS NOT NULL);
CREATE UNIQUE INDEX space_task_inbox_project ON public.space_task_inbox USING btree (user_id, project_id) WHERE (project_id IS NOT NULL);
CREATE INDEX space_task_inbox_newest ON public.space_task_inbox USING btree (user_id, space_id, at DESC);
CREATE INDEX space_task_inbox_space ON public.space_task_inbox USING btree (space_id);
CREATE INDEX space_task_inbox_task_id ON public.space_task_inbox USING btree (task_id) WHERE (task_id IS NOT NULL);
CREATE INDEX space_task_inbox_project_id ON public.space_task_inbox USING btree (project_id) WHERE (project_id IS NOT NULL);
CREATE INDEX space_task_inbox_actor ON public.space_task_inbox USING btree (actor_user_id) WHERE (actor_user_id IS NOT NULL);

-- +goose StatementBegin
DO $$
DECLARE
    tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['space_projects', 'space_project_teams', 'space_project_people', 'space_project_milestones', 'space_project_updates',
        'space_task_resources', 'space_team_cycles', 'space_task_comment_reactions', 'space_task_views', 'space_task_favorites',
        'space_task_subscriptions', 'space_task_inbox']
    LOOP
        EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', tbl);
        EXECUTE format('ALTER TABLE ONLY public.%I FORCE ROW LEVEL SECURITY', tbl);
        EXECUTE format('CREATE POLICY %I ON public.%I USING ((public.misty_rls_is_service() OR %s)) WITH CHECK (public.misty_rls_is_service())', tbl || '_members', tbl,
            CASE WHEN tbl IN ('space_task_favorites', 'space_task_subscriptions', 'space_task_inbox') THEN '(user_id = public.misty_rls_user_id())'
                 WHEN tbl = 'space_task_views' THEN '((shared OR (owner_user_id = public.misty_rls_user_id())) AND public.misty_is_space_member(space_id))'
                 ELSE 'public.misty_is_space_member(space_id)' END);
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down

DROP TABLE public.space_task_inbox;
DROP TABLE public.space_task_subscriptions;
DROP TABLE public.space_task_favorites;
DROP TABLE public.space_task_views;
DROP TABLE public.space_task_comment_reactions;
DELETE FROM public.space_task_comments WHERE parent_id IS NOT NULL;
ALTER TABLE public.space_task_comments DROP COLUMN parent_id, DROP COLUMN resolved_at, DROP COLUMN resolved_by_user_id;
DELETE FROM public.space_task_relations WHERE kind = 'duplicate';
ALTER TABLE public.space_task_relations DROP CONSTRAINT space_task_relations_kind_check;
ALTER TABLE public.space_task_relations ADD CONSTRAINT space_task_relations_kind_check CHECK ((kind = ANY (ARRAY['blocks'::text, 'related'::text])));
UPDATE public.space_tasks SET status = 'backlog' WHERE status = 'triage';
ALTER TABLE public.space_tasks DROP CONSTRAINT space_tasks_status_check;
ALTER TABLE public.space_tasks ADD CONSTRAINT space_tasks_status_check CHECK ((status = ANY (ARRAY['backlog'::text, 'todo'::text, 'in_progress'::text, 'in_review'::text, 'done'::text, 'canceled'::text])));
ALTER TABLE public.space_tasks DROP COLUMN project_id, DROP COLUMN milestone_id, DROP COLUMN cycle_id, DROP COLUMN estimate, DROP COLUMN due_told_on;
DROP TABLE public.space_team_cycles;
DROP TABLE public.space_task_resources;
DROP TABLE public.space_project_updates;
DROP TABLE public.space_project_milestones;
DROP TABLE public.space_project_people;
DROP FUNCTION public.misty_sees_project(text, text);
DROP TABLE public.space_project_teams;
DROP TABLE public.space_projects;

DROP TRIGGER space_members_join_default_team ON public.space_members;
DROP FUNCTION public.misty_space_member_joins_default_team();
UPDATE public.space_roles SET permissions = array_replace(permissions, 'teams.create', 'projects.create') WHERE 'teams.create' = ANY(permissions);
ALTER TABLE public.space_team_setups DROP COLUMN tone, DROP COLUMN triage, DROP COLUMN estimates, DROP COLUMN cycle_weeks, DROP COLUMN cycle_weekday, DROP COLUMN time_zone;
-- The team a Space started with goes only if nothing was ever put in it.
DELETE FROM public.space_teams t WHERE t.is_default AND NOT EXISTS (SELECT 1 FROM public.space_tasks s WHERE s.team_id = t.id);
ALTER TABLE public.space_teams DROP COLUMN private, DROP COLUMN is_default;

DROP POLICY space_team_members_read ON public.space_team_members;
DROP FUNCTION public.misty_sees_team(text, text);

ALTER TABLE public.space_teams RENAME TO space_projects;
ALTER TABLE public.space_team_members RENAME TO project_members;
ALTER TABLE public.space_team_setups RENAME TO space_project_setups;
ALTER TABLE public.space_team_columns RENAME TO space_project_columns;
ALTER TABLE public.space_team_fields RENAME TO space_project_fields;
ALTER TABLE public.project_members RENAME COLUMN team_id TO project_id;
ALTER TABLE public.space_project_setups RENAME COLUMN team_id TO project_id;
ALTER TABLE public.space_project_columns RENAME COLUMN team_id TO project_id;
ALTER TABLE public.space_project_fields RENAME COLUMN team_id TO project_id;
ALTER TABLE public.space_task_templates RENAME COLUMN team_id TO project_id;
ALTER TABLE public.space_tasks RENAME COLUMN team_id TO project_id;

-- +goose StatementBegin
DO $$
DECLARE
    item record;
    renamed text;
BEGIN
    FOR item IN SELECT c.conname AS name, t.relname AS tbl FROM pg_constraint c JOIN pg_class t ON t.oid = c.conrelid
        WHERE t.relnamespace = 'public'::regnamespace AND c.conname LIKE '%team%'
          AND t.relname IN ('space_projects', 'project_members', 'space_project_setups', 'space_project_columns', 'space_project_fields', 'space_task_templates', 'space_tasks')
    LOOP
        renamed := replace(replace(replace(item.name, 'space_team_members', 'project_members'), 'space_team', 'space_project'), 'team_id', 'project_id');
        EXECUTE format('ALTER TABLE public.%I RENAME CONSTRAINT %I TO %I', item.tbl, item.name, renamed);
    END LOOP;
    FOR item IN SELECT i.relname AS name FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid JOIN pg_class t ON t.oid = x.indrelid
        WHERE t.relnamespace = 'public'::regnamespace AND i.relname LIKE '%team%'
          AND t.relname IN ('space_projects', 'project_members', 'space_project_setups', 'space_project_columns', 'space_project_fields', 'space_task_templates', 'space_tasks')
    LOOP
        renamed := replace(replace(replace(item.name, 'space_team_members', 'project_members'), 'space_team', 'space_project'), 'team', 'project');
        EXECUTE format('ALTER INDEX public.%I RENAME TO %I', item.name, renamed);
    END LOOP;
    FOR item IN SELECT policyname AS name, tablename AS tbl FROM pg_policies
        WHERE schemaname = 'public' AND policyname LIKE '%team%'
          AND tablename IN ('space_projects', 'space_project_setups', 'space_project_columns', 'space_project_fields')
    LOOP
        renamed := replace(item.name, 'space_team', 'space_project');
        EXECUTE format('ALTER POLICY %I ON public.%I RENAME TO %I', item.name, item.tbl, renamed);
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_is_project_member(candidate_project_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public'
    AS $$
    SELECT EXISTS (SELECT 1 FROM project_members m
        JOIN space_members s ON s.space_id = m.space_id AND s.user_id = m.user_id
        WHERE m.project_id = candidate_project_id AND m.user_id = public.misty_rls_user_id())
$$;
-- +goose StatementEnd
CREATE POLICY project_members_read ON public.project_members USING ((public.misty_rls_is_service() OR public.misty_is_project_member(project_id) OR (user_id = public.misty_rls_user_id()))) WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_space_member_left() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    DELETE FROM project_members WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    UPDATE project_members pm SET role = 'admin'
    FROM (SELECT DISTINCT ON (m.project_id) m.project_id, m.user_id FROM project_members m
          WHERE m.space_id = OLD.space_id AND NOT EXISTS (
              SELECT 1 FROM project_members a WHERE a.project_id = m.project_id AND a.role = 'admin')
          ORDER BY m.project_id, m.created_at, m.user_id) heir
    WHERE pm.project_id = heir.project_id AND pm.user_id = heir.user_id;
    DELETE FROM space_join_requests WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
