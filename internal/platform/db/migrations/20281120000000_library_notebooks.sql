-- +goose Up

-- The Library becomes notebooks and pages. A notebook is a page that holds other pages. Each has a switch of its own: a
-- page is open to the Space when its switch is on and so is its notebook's, so a page can be more private than its
-- notebook and never more open. What the Library held until now was open to everyone in its Space, and stays so.
-- A picture or file put inside a page has no switch: whoever can see the page can see it, and nobody else.
ALTER TABLE public.space_artifacts
    ADD COLUMN notebook boolean DEFAULT false NOT NULL,
    ADD COLUMN notebook_id text,
    ADD COLUMN page_id text,
    ADD COLUMN shared boolean DEFAULT false NOT NULL,
    ADD COLUMN icon text DEFAULT ''::text NOT NULL,
    ADD COLUMN position double precision DEFAULT date_part('epoch'::text, clock_timestamp()) NOT NULL,
    ADD COLUMN trashed_at timestamp with time zone,
    ADD COLUMN trashed_by text;

UPDATE public.space_artifacts SET shared = true, position = date_part('epoch', created_at);

-- Nothing is deleted with its notebook by the database itself: a page let go that way would open to everyone.
ALTER TABLE public.space_artifacts
    ADD CONSTRAINT space_artifacts_notebook_check CHECK ((NOT (notebook AND (notebook_id IS NOT NULL)))),
    ADD CONSTRAINT space_artifacts_page_check CHECK (((page_id IS NULL) OR ((NOT notebook) AND (NOT shared) AND (notebook_id IS NULL)))),
    ADD CONSTRAINT space_artifacts_icon_check CHECK ((octet_length(icon) <= 64)),
    ADD CONSTRAINT space_artifacts_notebook_id_fkey FOREIGN KEY (notebook_id) REFERENCES public.space_artifacts(id),
    ADD CONSTRAINT space_artifacts_page_id_fkey FOREIGN KEY (page_id) REFERENCES public.space_artifacts(id),
    ADD CONSTRAINT space_artifacts_trashed_by_fkey FOREIGN KEY (trashed_by) REFERENCES public.users(id) ON DELETE SET NULL;

CREATE INDEX space_artifacts_notebook_idx ON public.space_artifacts USING btree (notebook_id) WHERE (notebook_id IS NOT NULL);
CREATE INDEX space_artifacts_page_idx ON public.space_artifacts USING btree (page_id) WHERE (page_id IS NOT NULL);
CREATE INDEX space_artifacts_trashed_idx ON public.space_artifacts USING btree (trashed_at) WHERE (trashed_at IS NOT NULL);
CREATE INDEX space_artifacts_trashed_by_idx ON public.space_artifacts USING btree (trashed_by) WHERE (trashed_by IS NOT NULL);

-- +goose StatementBegin
CREATE FUNCTION public.misty_sees_artifact(candidate_artifact_id text, candidate_user_id text) RETURNS boolean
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

DROP POLICY space_artifacts_members ON public.space_artifacts;
CREATE POLICY space_artifacts_members ON public.space_artifacts
    USING ((public.misty_rls_is_service() OR public.misty_sees_artifact(id, public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));
DROP POLICY space_artifact_versions_members ON public.space_artifact_versions;
CREATE POLICY space_artifact_versions_members ON public.space_artifact_versions
    USING ((public.misty_rls_is_service() OR public.misty_sees_artifact(artifact_id, public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

-- +goose Down

DROP POLICY IF EXISTS space_artifact_versions_members ON public.space_artifact_versions;
CREATE POLICY space_artifact_versions_members ON public.space_artifact_versions
    USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
    WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));
DROP POLICY IF EXISTS space_artifacts_members ON public.space_artifacts;
CREATE POLICY space_artifacts_members ON public.space_artifacts
    USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
    WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

DROP FUNCTION IF EXISTS public.misty_sees_artifact(text, text);

-- Someone's private pages must not open to everyone when the switches go.
DELETE FROM public.space_artifact_versions v USING public.space_artifacts a
    LEFT JOIN public.space_artifacts p ON p.id = a.page_id
    LEFT JOIN public.space_artifacts n ON n.id = COALESCE(p.notebook_id, a.notebook_id)
    WHERE v.artifact_id = a.id AND NOT (COALESCE(p.shared, a.shared) AND COALESCE(n.shared, true));
ALTER TABLE public.space_artifacts
    DROP CONSTRAINT IF EXISTS space_artifacts_page_id_fkey,
    DROP CONSTRAINT IF EXISTS space_artifacts_notebook_id_fkey;
DELETE FROM public.space_artifacts a WHERE NOT EXISTS (SELECT 1 FROM public.space_artifact_versions v WHERE v.artifact_id = a.id);

ALTER TABLE public.space_artifacts
    DROP CONSTRAINT IF EXISTS space_artifacts_trashed_by_fkey,
    DROP CONSTRAINT IF EXISTS space_artifacts_page_check,
    DROP CONSTRAINT IF EXISTS space_artifacts_icon_check,
    DROP CONSTRAINT IF EXISTS space_artifacts_notebook_check,
    DROP COLUMN IF EXISTS trashed_by,
    DROP COLUMN IF EXISTS trashed_at,
    DROP COLUMN IF EXISTS position,
    DROP COLUMN IF EXISTS icon,
    DROP COLUMN IF EXISTS shared,
    DROP COLUMN IF EXISTS page_id,
    DROP COLUMN IF EXISTS notebook_id,
    DROP COLUMN IF EXISTS notebook;
