-- +goose Up

-- DOCS-02: Restore misty_run_hides in misty_sees_artifact, prevent parent deletion from
-- silently exposing private children via ON DELETE SET NULL, and enforce multi-level
-- ancestor privacy in misty_open_place and misty_memory_places.
ALTER TABLE public.space_artifacts
    DROP CONSTRAINT IF EXISTS space_artifacts_parent_id_fkey,
    ADD CONSTRAINT space_artifacts_parent_id_fkey FOREIGN KEY (parent_artifact_id) REFERENCES public.space_artifacts(id) ON DELETE NO ACTION;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_sees_artifact(candidate_artifact_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    WITH RECURSIVE chain AS (
        SELECT a.id, a.space_id, a.created_by, a.shared, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
        FROM space_artifacts a
        WHERE a.id = candidate_artifact_id
        UNION ALL
        SELECT p.id, p.space_id, p.created_by, p.shared, p.page_id, p.parent_artifact_id, p.notebook_id, c.depth + 1
        FROM chain c
        JOIN space_artifacts p ON p.id = COALESCE(c.page_id, c.parent_artifact_id, c.notebook_id)
        WHERE c.depth < 32
    )
    SELECT EXISTS (
        SELECT 1
        FROM chain root
        JOIN space_members s ON s.space_id = root.space_id AND s.user_id = candidate_user_id
        WHERE root.depth = 0
          AND NOT EXISTS (
              SELECT 1 FROM chain anc
              WHERE misty_run_hides('page', anc.id, candidate_user_id)
          )
          AND (
              root.created_by = candidate_user_id
              OR (
                  root.page_id IS NOT NULL
                  AND EXISTS (SELECT 1 FROM chain p WHERE p.depth = 1 AND p.created_by = candidate_user_id)
              )
              OR NOT EXISTS (
                  SELECT 1 FROM chain anc
                  WHERE (anc.depth = 0 AND anc.page_id IS NULL AND NOT anc.shared)
                     OR (anc.depth > 0 AND NOT anc.shared)
              )
          )
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_open_place(place_kind text, candidate_place_id text) RETURNS boolean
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
        WHEN 'page' THEN (
            WITH RECURSIVE chain AS (
                SELECT a.id, a.shared, a.trashed_at, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
                FROM space_artifacts a
                WHERE a.id = candidate_place_id
                UNION ALL
                SELECT p.id, p.shared, p.trashed_at, p.page_id, p.parent_artifact_id, p.notebook_id, c.depth + 1
                FROM chain c
                JOIN space_artifacts p ON p.id = COALESCE(c.page_id, c.parent_artifact_id, c.notebook_id)
                WHERE c.depth < 32
            )
            SELECT EXISTS (SELECT 1 FROM chain WHERE depth = 0)
               AND NOT EXISTS (
                   SELECT 1 FROM chain anc
                   WHERE anc.trashed_at IS NOT NULL
                      OR (anc.depth = 0 AND anc.page_id IS NULL AND NOT anc.shared)
                      OR (anc.depth > 0 AND NOT anc.shared)
               )
        )
        ELSE place_kind = 'workspace' END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_memory_places(candidate_space_ids text[])
    RETURNS TABLE(space_id text, kind text, place_id text, parent_id text, name text, is_group boolean, remember boolean)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    WITH RECURSIVE art_chain AS (
        SELECT a.id AS root_id, a.id AS cur_id, a.space_id, a.name, a.notebook,
               COALESCE(a.parent_artifact_id, a.notebook_id, '') AS direct_parent,
               a.page_id, a.parent_artifact_id, a.notebook_id,
               (a.shared AND a.trashed_at IS NULL) AS all_open,
               ARRAY[a.id] AS anc_ids,
               0 AS depth
        FROM space_artifacts a
        WHERE (candidate_space_ids IS NULL OR a.space_id = ANY(candidate_space_ids))
          AND a.page_id IS NULL
        UNION ALL
        SELECT c.root_id, p.id, c.space_id, c.name, c.notebook, c.direct_parent,
               p.page_id, p.parent_artifact_id, p.notebook_id,
               (c.all_open AND p.shared AND p.trashed_at IS NULL),
               c.anc_ids || p.id,
               c.depth + 1
        FROM art_chain c
        JOIN space_artifacts p ON p.id = COALESCE(c.page_id, c.parent_artifact_id, c.notebook_id)
        WHERE c.depth < 32
    ),
    art_roots AS (
        SELECT DISTINCT ON (root_id) root_id, space_id, name, notebook, direct_parent, all_open, anc_ids
        FROM art_chain
        ORDER BY root_id, depth DESC
    )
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
    SELECT a.space_id, 'page', a.root_id, a.direct_parent, a.name, a.notebook,
        NOT EXISTS (SELECT 1 FROM memory_exclusions x WHERE x.kind = 'page' AND x.place_id = ANY(a.anc_ids))
    FROM art_roots a
    WHERE a.all_open
    UNION ALL
    SELECT w.space_id, 'workspace', w.id, '', w.name, false, false
    FROM space_shared_workspaces w
    WHERE (candidate_space_ids IS NULL OR w.space_id = ANY(candidate_space_ids))
      AND w.archived_at IS NULL
$$;
-- +goose StatementEnd

-- TEAM-14: Tighten defense-in-depth RLS on shared workspace turn reactions so restricted workspaces
-- are only readable/writable by members who can actually see that workspace.
DROP POLICY IF EXISTS space_shared_turn_reactions_member_policy ON public.space_shared_turn_reactions;
CREATE POLICY space_shared_turn_reactions_member_policy ON public.space_shared_turn_reactions
    USING ((public.misty_rls_is_service() OR public.misty_sees_shared_workspace(workspace_id, public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_sees_shared_workspace(workspace_id, public.misty_rls_user_id()))));

-- TEAM-27: Allow VM-backed Build threads ('machine') in owner_build_threads.worktree_mode.
ALTER TABLE public.owner_build_threads
    DROP CONSTRAINT IF EXISTS owner_build_threads_worktree_mode_check,
    ADD CONSTRAINT owner_build_threads_worktree_mode_check CHECK ((worktree_mode = ANY (ARRAY['local'::text, 'worktree'::text, 'machine'::text])));

-- CHAT-28: Allow queued attachments up to 64 MiB (matching desktop/phone/server API limits).
ALTER TABLE public.owner_queued_attachments
    DROP CONSTRAINT IF EXISTS owner_queued_attachments_byte_size_check,
    ADD CONSTRAINT owner_queued_attachments_byte_size_check CHECK (((byte_size > 0) AND (byte_size <= 67108864)));

-- +goose Down

ALTER TABLE public.owner_queued_attachments
    DROP CONSTRAINT IF EXISTS owner_queued_attachments_byte_size_check,
    ADD CONSTRAINT owner_queued_attachments_byte_size_check CHECK (((byte_size > 0) AND (byte_size <= 10485760)));

ALTER TABLE public.owner_build_threads
    DROP CONSTRAINT IF EXISTS owner_build_threads_worktree_mode_check,
    ADD CONSTRAINT owner_build_threads_worktree_mode_check CHECK ((worktree_mode = ANY (ARRAY['local'::text, 'worktree'::text])));

DROP POLICY IF EXISTS space_shared_turn_reactions_member_policy ON public.space_shared_turn_reactions;
CREATE POLICY space_shared_turn_reactions_member_policy ON public.space_shared_turn_reactions
    USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
    WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_open_place(place_kind text, candidate_place_id text) RETURNS boolean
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
CREATE OR REPLACE FUNCTION public.misty_sees_artifact(candidate_artifact_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    WITH RECURSIVE chain AS (
        SELECT a.id, a.space_id, a.created_by, a.shared, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
        FROM space_artifacts a
        WHERE a.id = candidate_artifact_id
        UNION ALL
        SELECT p.id, p.space_id, p.created_by, p.shared, p.page_id, p.parent_artifact_id, p.notebook_id, c.depth + 1
        FROM chain c
        JOIN space_artifacts p ON p.id = COALESCE(c.page_id, c.parent_artifact_id, c.notebook_id)
        WHERE c.depth < 32
    )
    SELECT EXISTS (
        SELECT 1
        FROM chain root
        JOIN space_members s ON s.space_id = root.space_id AND s.user_id = candidate_user_id
        WHERE root.depth = 0
          AND (
              root.created_by = candidate_user_id
              OR (
                  root.page_id IS NOT NULL
                  AND EXISTS (SELECT 1 FROM chain p WHERE p.depth = 1 AND p.created_by = candidate_user_id)
              )
              OR NOT EXISTS (
                  SELECT 1 FROM chain anc
                  WHERE (anc.depth = 0 AND anc.page_id IS NULL AND NOT anc.shared)
                     OR (anc.depth > 0 AND NOT anc.shared)
              )
          )
    )
$$;
-- +goose StatementEnd

ALTER TABLE public.space_artifacts
    DROP CONSTRAINT IF EXISTS space_artifacts_parent_id_fkey,
    ADD CONSTRAINT space_artifacts_parent_id_fkey FOREIGN KEY (parent_artifact_id) REFERENCES public.space_artifacts(id) ON DELETE SET NULL;
