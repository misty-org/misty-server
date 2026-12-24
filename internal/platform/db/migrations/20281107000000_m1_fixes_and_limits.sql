-- +goose Up

-- Milestone 1: Enforce the 15-member Space cap for new joins (existing Spaces over 15 keep their
-- members but cannot add another) and restrict Space memory publication writes to their writer.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_assign_space_portrait() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  IF TG_OP='UPDATE' THEN
    IF NEW.space_id<>OLD.space_id OR (OLD.portrait_slot IS NOT NULL AND NEW.portrait_slot IS DISTINCT FROM OLD.portrait_slot) THEN
      RAISE EXCEPTION 'membership portrait is fixed' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('spaces:people:' || NEW.space_id));
  IF (SELECT count(*) FROM space_members WHERE space_id=NEW.space_id) >= 15 THEN
    RAISE EXCEPTION 'space member limit reached' USING ERRCODE='23514', CONSTRAINT='space_members_human_limit';
  END IF;
  SELECT s INTO STRICT NEW.portrait_slot FROM generate_series(0,63) s
    WHERE NOT EXISTS (SELECT FROM space_members m WHERE m.space_id=NEW.space_id AND m.portrait_slot=s)
    ORDER BY s LIMIT 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd

DROP POLICY IF EXISTS space_memory_publications_member ON public.space_memory_publications;

CREATE POLICY space_memory_publications_read ON public.space_memory_publications
    FOR SELECT
    USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

CREATE POLICY space_memory_publications_writer ON public.space_memory_publications
    FOR ALL
    USING (public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND published_by = public.misty_rls_user_id()))
    WITH CHECK (public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND published_by = public.misty_rls_user_id()));

-- +goose Down

DROP POLICY IF EXISTS space_memory_publications_writer ON public.space_memory_publications;
DROP POLICY IF EXISTS space_memory_publications_read ON public.space_memory_publications;

CREATE POLICY space_memory_publications_member ON public.space_memory_publications
    USING (public.misty_rls_is_service() OR public.misty_is_space_member(space_id))
    WITH CHECK (public.misty_rls_is_service() OR public.misty_is_space_member(space_id));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_assign_space_portrait() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  IF TG_OP='UPDATE' THEN
    IF NEW.space_id<>OLD.space_id OR (OLD.portrait_slot IS NOT NULL AND NEW.portrait_slot IS DISTINCT FROM OLD.portrait_slot) THEN
      RAISE EXCEPTION 'membership portrait is fixed' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('spaces:people:' || NEW.space_id));
  IF (SELECT count(*) FROM space_members WHERE space_id=NEW.space_id) >= 64 THEN
    RAISE EXCEPTION 'space member limit reached' USING ERRCODE='23514', CONSTRAINT='space_members_human_limit';
  END IF;
  SELECT s INTO STRICT NEW.portrait_slot FROM generate_series(0,63) s
    WHERE NOT EXISTS (SELECT FROM space_members m WHERE m.space_id=NEW.space_id AND m.portrait_slot=s)
    ORDER BY s LIMIT 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd
