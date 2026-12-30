-- +goose Up

-- DOCS-01, DOCS-02: Typed documents, task/thread links, and multi-level document nesting.
ALTER TABLE public.space_artifacts
    ADD COLUMN doc_type text DEFAULT ''::text NOT NULL,
    ADD COLUMN task_id text,
    ADD COLUMN thread_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN parent_artifact_id text;

ALTER TABLE public.space_artifacts
    ADD CONSTRAINT space_artifacts_doc_type_check CHECK ((char_length(doc_type) <= 32)),
    ADD CONSTRAINT space_artifacts_thread_id_check CHECK ((char_length(thread_id) <= 128)),
    ADD CONSTRAINT space_artifacts_parent_not_self CHECK ((parent_artifact_id IS NULL OR parent_artifact_id <> id)),
    ADD CONSTRAINT space_artifacts_parent_id_fkey FOREIGN KEY (parent_artifact_id) REFERENCES public.space_artifacts(id) ON DELETE SET NULL,
    ADD CONSTRAINT space_artifacts_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE SET NULL;

CREATE INDEX space_artifacts_parent_idx ON public.space_artifacts USING btree (parent_artifact_id) WHERE (parent_artifact_id IS NOT NULL);
CREATE INDEX space_artifacts_task_idx ON public.space_artifacts USING btree (task_id) WHERE (task_id IS NOT NULL);
CREATE INDEX space_artifacts_thread_idx ON public.space_artifacts USING btree (space_id, thread_id) WHERE (thread_id <> ''::text);
CREATE INDEX space_artifacts_doc_type_idx ON public.space_artifacts USING btree (space_id, doc_type) WHERE (doc_type <> ''::text);

-- Multi-level ancestor visibility check: a nested document is never more open than any ancestor.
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

-- DOCS-16: Version history actor attribution (you, agent, multiple agents, external) + chat jump link.
ALTER TABLE public.space_artifact_versions
    ADD COLUMN actor_kind text DEFAULT 'you'::text NOT NULL,
    ADD COLUMN actor_agent_label text DEFAULT ''::text NOT NULL,
    ADD COLUMN actor_conversation_id text DEFAULT ''::text NOT NULL;

ALTER TABLE public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_actor_kind_check CHECK ((actor_kind IN ('you', 'agent', 'agents', 'external'))),
    ADD CONSTRAINT space_artifact_versions_actor_label_check CHECK ((char_length(actor_agent_label) <= 128)),
    ADD CONSTRAINT space_artifact_versions_actor_conv_check CHECK ((char_length(actor_conversation_id) <= 128));

UPDATE public.space_artifact_versions
SET actor_kind = 'agent'
WHERE (actor_bot_id <> ''::text OR actor_run_id <> ''::text) AND actor_kind = 'you';

-- DOCS-18: User-configurable Trash retention period per Space.
ALTER TABLE public.spaces
    ADD COLUMN trash_retention_days integer DEFAULT 30 NOT NULL;

ALTER TABLE public.spaces
    ADD CONSTRAINT spaces_trash_retention_days_check CHECK ((trash_retention_days IN (7, 14, 30, 60, 90)));

-- +goose Down

ALTER TABLE public.spaces
    DROP CONSTRAINT IF EXISTS spaces_trash_retention_days_check,
    DROP COLUMN IF EXISTS trash_retention_days;

ALTER TABLE public.space_artifact_versions
    DROP CONSTRAINT IF EXISTS space_artifact_versions_actor_conv_check,
    DROP CONSTRAINT IF EXISTS space_artifact_versions_actor_label_check,
    DROP CONSTRAINT IF EXISTS space_artifact_versions_actor_kind_check,
    DROP COLUMN IF EXISTS actor_conversation_id,
    DROP COLUMN IF EXISTS actor_agent_label,
    DROP COLUMN IF EXISTS actor_kind;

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

DROP INDEX IF EXISTS public.space_artifacts_doc_type_idx;
DROP INDEX IF EXISTS public.space_artifacts_thread_idx;
DROP INDEX IF EXISTS public.space_artifacts_task_idx;
DROP INDEX IF EXISTS public.space_artifacts_parent_idx;

ALTER TABLE public.space_artifacts
    DROP CONSTRAINT IF EXISTS space_artifacts_task_id_fkey,
    DROP CONSTRAINT IF EXISTS space_artifacts_parent_id_fkey,
    DROP CONSTRAINT IF EXISTS space_artifacts_parent_not_self,
    DROP CONSTRAINT IF EXISTS space_artifacts_thread_id_check,
    DROP CONSTRAINT IF EXISTS space_artifacts_doc_type_check,
    DROP COLUMN IF EXISTS parent_artifact_id,
    DROP COLUMN IF EXISTS thread_id,
    DROP COLUMN IF EXISTS task_id,
    DROP COLUMN IF EXISTS doc_type;
