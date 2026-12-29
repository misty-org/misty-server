-- +goose Up

-- Scope per-place approvals to the specific channel, team, page or shared workspace asked about.
ALTER TABLE public.owner_bot_questions
    ADD COLUMN place text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_bot_questions_place_check CHECK ((char_length(place) <= 256));

-- Mark external/web outside-text sources read by a run family so starting more agents still asks.
ALTER TABLE public.owner_run_sources
    ADD COLUMN source_kind text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_run_sources_source_kind_check CHECK ((source_kind = ANY (ARRAY[''::text, 'web'::text, 'outside'::text])));

-- Include active shared workspaces for the Work permissions document (never remembered into memory).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_memory_places(candidate_space_ids text[])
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
    UNION ALL
    SELECT w.space_id, 'workspace', w.id, '', w.name, false, false
    FROM space_shared_workspaces w
    WHERE (candidate_space_ids IS NULL OR w.space_id = ANY(candidate_space_ids))
      AND w.archived_at IS NULL
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_memory_places(candidate_space_ids text[])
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

ALTER TABLE public.owner_run_sources
    DROP CONSTRAINT IF EXISTS owner_run_sources_source_kind_check,
    DROP COLUMN IF EXISTS source_kind;

ALTER TABLE public.owner_bot_questions
    DROP CONSTRAINT IF EXISTS owner_bot_questions_place_check,
    DROP COLUMN IF EXISTS place;
