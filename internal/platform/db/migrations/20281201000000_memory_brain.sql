-- +goose Up

-- What agents remember. A fact is one sentence with the places it came from, an event is one dated line for a finished
-- chat or job, and how-tos stay in memory_files. A fact is shown only while every place it came from is still open to
-- the whole Space, which is read from the real switches each time, so making something private hides it at once.

CREATE TABLE public.memory_facts (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    space_id text,
    shared boolean DEFAULT false NOT NULL,
    statement text NOT NULL,
    origin text DEFAULT 'you'::text NOT NULL,
    needs_look boolean DEFAULT false NOT NULL,
    replaced_by text,
    replaced_at timestamp with time zone,
    learned_at timestamp with time zone DEFAULT now() NOT NULL,
    confirmed_at timestamp with time zone DEFAULT now() NOT NULL,
    forgotten_at timestamp with time zone,
    closed_since timestamp with time zone,
    revision bigint DEFAULT 1 NOT NULL,
    search_tsv tsvector GENERATED ALWAYS AS (to_tsvector('english'::regconfig, statement)) STORED,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_facts_pkey PRIMARY KEY (id),
    CONSTRAINT memory_facts_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT memory_facts_statement_check CHECK (((char_length(statement) >= 1) AND (char_length(statement) <= 400))),
    CONSTRAINT memory_facts_origin_check CHECK ((origin = ANY (ARRAY['you'::text, 'agent'::text, 'website'::text]))),
    CONSTRAINT memory_facts_shared_check CHECK (((NOT shared) OR (space_id IS NOT NULL))),
    CONSTRAINT memory_facts_replaced_check CHECK (((replaced_by IS NULL) OR (replaced_at IS NOT NULL))),
    CONSTRAINT memory_facts_revision_check CHECK ((revision >= 1)),
    CONSTRAINT memory_facts_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT memory_facts_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT memory_facts_replaced_by_fkey FOREIGN KEY (replaced_by) REFERENCES public.memory_facts(id) ON DELETE SET NULL
);
CREATE INDEX memory_facts_owner_idx ON public.memory_facts USING btree (owner_user_id, learned_at DESC) WHERE (forgotten_at IS NULL);
CREATE INDEX memory_facts_space_idx ON public.memory_facts USING btree (space_id, learned_at DESC) WHERE (space_id IS NOT NULL);
CREATE INDEX memory_facts_replaced_by_idx ON public.memory_facts USING btree (replaced_by) WHERE (replaced_by IS NOT NULL);
CREATE INDEX memory_facts_gone_idx ON public.memory_facts USING btree (COALESCE(forgotten_at, closed_since)) WHERE ((forgotten_at IS NOT NULL) OR (closed_since IS NOT NULL));
CREATE INDEX memory_facts_search_idx ON public.memory_facts USING gin (search_tsv);

-- Who or what a fact is about. The graph gathers facts by subject_key.
CREATE TABLE public.memory_fact_subjects (
    fact_id text NOT NULL,
    subject_key text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    "position" smallint DEFAULT 0 NOT NULL,
    CONSTRAINT memory_fact_subjects_pkey PRIMARY KEY (fact_id, subject_key),
    CONSTRAINT memory_fact_subjects_kind_check CHECK ((kind = ANY (ARRAY['person'::text, 'project'::text, 'topic'::text]))),
    CONSTRAINT memory_fact_subjects_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 60))),
    CONSTRAINT memory_fact_subjects_fact_fkey FOREIGN KEY (fact_id) REFERENCES public.memory_facts(id) ON DELETE CASCADE
);

-- place_id is the channel, team, page, chat, job or file, and item_id the message, task or comment in it. When the item
-- goes, so does what was learned from it.
CREATE TABLE public.memory_fact_sources (
    fact_id text NOT NULL,
    kind text NOT NULL,
    place_id text NOT NULL,
    item_id text DEFAULT ''::text NOT NULL,
    happened_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_fact_sources_pkey PRIMARY KEY (fact_id, kind, place_id, item_id),
    CONSTRAINT memory_fact_sources_kind_check CHECK ((kind = ANY (ARRAY['channel'::text, 'team'::text, 'page'::text, 'chat'::text, 'job'::text, 'file'::text]))),
    CONSTRAINT memory_fact_sources_fact_fkey FOREIGN KEY (fact_id) REFERENCES public.memory_facts(id) ON DELETE CASCADE
);
CREATE INDEX memory_fact_sources_place_idx ON public.memory_fact_sources USING btree (kind, place_id);

CREATE TABLE public.memory_events (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    kind text NOT NULL,
    source_id text NOT NULL,
    title text NOT NULL,
    line text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'completed'::text NOT NULL,
    happened_at timestamp with time zone DEFAULT now() NOT NULL,
    forgotten_at timestamp with time zone,
    search_tsv tsvector GENERATED ALWAYS AS ((setweight(to_tsvector('english'::regconfig, title), 'A'::"char") || setweight(to_tsvector('english'::regconfig, line), 'B'::"char"))) STORED,
    CONSTRAINT memory_events_pkey PRIMARY KEY (id),
    CONSTRAINT memory_events_source_key UNIQUE (owner_user_id, kind, source_id),
    CONSTRAINT memory_events_kind_check CHECK ((kind = ANY (ARRAY['chat'::text, 'job'::text]))),
    CONSTRAINT memory_events_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 160))),
    CONSTRAINT memory_events_line_check CHECK ((char_length(line) <= 280)),
    CONSTRAINT memory_events_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX memory_events_owner_idx ON public.memory_events USING btree (owner_user_id, happened_at DESC) WHERE (forgotten_at IS NULL);
CREATE INDEX memory_events_search_idx ON public.memory_events USING gin (search_tsv);

-- Which chat or job loaded which memory. It draws the lines to what agents are doing now, and counts for its owner only.
CREATE TABLE public.memory_uses (
    owner_user_id text NOT NULL,
    session_id text NOT NULL,
    kind text NOT NULL,
    memory_id text NOT NULL,
    used_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_uses_pkey PRIMARY KEY (owner_user_id, session_id, kind, memory_id),
    CONSTRAINT memory_uses_kind_check CHECK ((kind = ANY (ARRAY['fact'::text, 'event'::text, 'how_to'::text]))),
    CONSTRAINT memory_uses_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX memory_uses_memory_idx ON public.memory_uses USING btree (owner_user_id, kind, memory_id);

-- "Agents can remember this", switched off.
CREATE TABLE public.memory_exclusions (
    kind text NOT NULL,
    place_id text NOT NULL,
    space_id text NOT NULL,
    set_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_exclusions_pkey PRIMARY KEY (kind, place_id),
    CONSTRAINT memory_exclusions_kind_check CHECK ((kind = ANY (ARRAY['channel'::text, 'team'::text, 'page'::text]))),
    CONSTRAINT memory_exclusions_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT memory_exclusions_set_by_fkey FOREIGN KEY (set_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);
CREATE INDEX memory_exclusions_space_idx ON public.memory_exclusions USING btree (space_id);
CREATE INDEX memory_exclusions_set_by_idx ON public.memory_exclusions USING btree (set_by_user_id) WHERE (set_by_user_id IS NOT NULL);

-- How often someone's memory refreshes and on which of their computers.
CREATE TABLE public.memory_refresh (
    user_id text NOT NULL,
    every_minutes integer DEFAULT 60 NOT NULL,
    device_id text DEFAULT ''::text NOT NULL,
    engine_id text DEFAULT ''::text NOT NULL,
    model text DEFAULT ''::text NOT NULL,
    token_limit integer DEFAULT 20000 NOT NULL,
    since timestamp with time zone DEFAULT (now() - '30 days'::interval) NOT NULL,
    asked_at timestamp with time zone,
    last_at timestamp with time zone,
    last_state text DEFAULT ''::text NOT NULL,
    last_learned integer DEFAULT 0 NOT NULL,
    last_tokens integer DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_refresh_pkey PRIMARY KEY (user_id),
    CONSTRAINT memory_refresh_every_check CHECK ((every_minutes = ANY (ARRAY[0, 15, 60, 360, 1440]))),
    CONSTRAINT memory_refresh_tokens_check CHECK (((token_limit >= 2000) AND (token_limit <= 200000))),
    CONSTRAINT memory_refresh_state_check CHECK ((last_state = ANY (ARRAY[''::text, 'learned'::text, 'nothing_new'::text, 'failed'::text]))),
    CONSTRAINT memory_refresh_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

-- How far the refresh has read: '' is the person's own chats and jobs, anything else is a Space.
CREATE TABLE public.memory_refresh_reads (
    user_id text NOT NULL,
    space_id text NOT NULL,
    through timestamp with time zone NOT NULL,
    after_id text DEFAULT ''::text NOT NULL COLLATE pg_catalog."C",
    CONSTRAINT memory_refresh_reads_pkey PRIMARY KEY (user_id, space_id),
    CONSTRAINT memory_refresh_reads_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

-- A how-to that Misty offers to keep.
CREATE TABLE public.memory_offers (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    title text NOT NULL,
    content text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    answered_at timestamp with time zone,
    CONSTRAINT memory_offers_pkey PRIMARY KEY (id),
    CONSTRAINT memory_offers_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 120))),
    CONSTRAINT memory_offers_content_check CHECK (((char_length(content) >= 1) AND (char_length(content) <= 4000))),
    CONSTRAINT memory_offers_reason_check CHECK ((char_length(reason) <= 240)),
    CONSTRAINT memory_offers_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX memory_offers_title_idx ON public.memory_offers USING btree (owner_user_id, lower(title));

ALTER TABLE public.memory_facts ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_facts FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_fact_subjects ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_fact_subjects FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_fact_sources ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_fact_sources FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_events FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_uses ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_uses FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_exclusions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_exclusions FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_refresh ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_refresh FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_refresh_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_refresh_reads FORCE ROW LEVEL SECURITY;
ALTER TABLE public.memory_offers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_offers FORCE ROW LEVEL SECURITY;

-- Someone reads their own rows directly. What a teammate shared is read by the server alone, which checks its places.
CREATE POLICY memory_facts_owner ON public.memory_facts
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));
CREATE POLICY memory_fact_subjects_owner ON public.memory_fact_subjects
    USING ((public.misty_rls_is_service() OR (EXISTS (SELECT 1 FROM public.memory_facts f WHERE f.id = fact_id AND f.owner_user_id = public.misty_rls_user_id()))))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_fact_sources_owner ON public.memory_fact_sources
    USING ((public.misty_rls_is_service() OR (EXISTS (SELECT 1 FROM public.memory_facts f WHERE f.id = fact_id AND f.owner_user_id = public.misty_rls_user_id()))))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_events_owner ON public.memory_events
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_uses_owner ON public.memory_uses
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_exclusions_service ON public.memory_exclusions
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_refresh_owner ON public.memory_refresh
    USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_refresh_reads_owner ON public.memory_refresh_reads
    USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());
CREATE POLICY memory_offers_owner ON public.memory_offers
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK (public.misty_rls_is_service());

-- The one rule for what may be remembered. It lists the places everyone in a Space can open: channels no role or person
-- is kept out of, open teams, and shared pages. remember is false when someone switched memory off for the place.
-- NULL asks for every Space.
-- +goose StatementBegin
CREATE FUNCTION public.misty_memory_places(candidate_space_ids text[])
    RETURNS TABLE(space_id text, kind text, place_id text, parent_id text, name text, is_group boolean, remember boolean)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT c.space_id, 'channel', c.id, '', c.title, false,
        NOT EXISTS (SELECT 1 FROM memory_exclusions x WHERE x.kind = 'channel' AND x.place_id = c.id)
    FROM space_conversations c
    JOIN space_roles r ON r.space_id = c.space_id AND r.is_default
    WHERE (candidate_space_ids IS NULL OR c.space_id = ANY(candidate_space_ids))
      AND c.audience = 'space' AND c.kind = 'text'
      AND r.permissions && ARRAY['messages.read', 'administrator']
      AND NOT EXISTS (SELECT 1 FROM space_conversation_overwrites o WHERE o.conversation_id = c.id AND 'messages.read' = ANY(o.deny))
    UNION ALL
    SELECT t.space_id, 'team', t.id, '', t.name, false,
        NOT EXISTS (SELECT 1 FROM memory_exclusions x WHERE x.kind = 'team' AND x.place_id = t.id)
    FROM space_teams t
    WHERE (candidate_space_ids IS NULL OR t.space_id = ANY(candidate_space_ids)) AND NOT t.private
    UNION ALL
    SELECT a.space_id, 'page', a.id, COALESCE(a.notebook_id, ''), a.name, a.notebook,
        NOT EXISTS (SELECT 1 FROM memory_exclusions x WHERE x.kind = 'page' AND x.place_id IN (a.id, a.notebook_id))
    FROM space_artifacts a
    LEFT JOIN space_artifacts n ON n.id = a.notebook_id
    WHERE (candidate_space_ids IS NULL OR a.space_id = ANY(candidate_space_ids))
      AND a.shared AND a.trashed_at IS NULL AND COALESCE(n.shared, true) AND n.trashed_at IS NULL
$$;
-- +goose StatementEnd

-- What agents already did becomes the past, so memory doesn't start empty.
INSERT INTO public.memory_events(id, owner_user_id, kind, source_id, title, state, happened_at)
    SELECT 'evt_' || gen_random_uuid(), s.owner_user_id, 'chat', s.id, left(btrim(s.title), 160), 'completed', s.updated_at
    FROM public.owner_agent_sessions s
    WHERE btrim(s.title) <> '' AND EXISTS (
        SELECT 1 FROM public.owner_agent_turns t WHERE t.session_id = s.id AND t.state = 'completed' AND t.job_id = '');
INSERT INTO public.memory_events(id, owner_user_id, kind, source_id, title, line, state, happened_at)
    SELECT 'evt_' || gen_random_uuid(), j.owner_user_id, 'job', j.id, left(btrim(j.title), 160),
        '', j.state, j.finished_at
    FROM public.owner_bot_jobs j
    WHERE btrim(j.title) <> '' AND j.finished_at IS NOT NULL AND j.state = ANY (ARRAY['completed', 'failed', 'stuck']);

-- +goose Down

DROP FUNCTION IF EXISTS public.misty_memory_places(text[]);
DROP TABLE IF EXISTS public.memory_offers;
DROP TABLE IF EXISTS public.memory_refresh_reads;
DROP TABLE IF EXISTS public.memory_refresh;
DROP TABLE IF EXISTS public.memory_exclusions;
DROP TABLE IF EXISTS public.memory_uses;
DROP TABLE IF EXISTS public.memory_events;
DROP TABLE IF EXISTS public.memory_fact_sources;
DROP TABLE IF EXISTS public.memory_fact_subjects;
DROP TABLE IF EXISTS public.memory_facts;
