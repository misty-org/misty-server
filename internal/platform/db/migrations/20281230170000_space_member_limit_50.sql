-- +goose Up
-- Raise Space human member limit from 15 to 50 (portrait slots 0..63 cover up to 64).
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
  IF (SELECT count(*) FROM space_members WHERE space_id=NEW.space_id) >= 50 THEN
    RAISE EXCEPTION 'space member limit reached' USING ERRCODE='23514', CONSTRAINT='space_members_human_limit';
  END IF;
  SELECT s INTO STRICT NEW.portrait_slot FROM generate_series(0,63) s
    WHERE NOT EXISTS (SELECT FROM space_members m WHERE m.space_id=NEW.space_id AND m.portrait_slot=s)
    ORDER BY s LIMIT 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE INDEX IF NOT EXISTS space_messages_channel_unread_idx
  ON public.space_messages (space_id, conversation_id, seq DESC)
  WHERE thread_root_id IS NULL;

-- +goose Down
DROP INDEX IF EXISTS public.space_messages_channel_unread_idx;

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
