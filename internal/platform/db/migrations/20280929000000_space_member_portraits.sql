-- +goose Up
SELECT set_config('app.rls_mode','service',true);

ALTER TABLE space_members ADD COLUMN portrait_slot smallint
  CHECK (portrait_slot BETWEEN 0 AND 63);

-- Keep every pre-existing membership. Overflow members remain unassigned
-- until a slot becomes available, without moving any assigned portrait.
WITH ranked AS (
  SELECT space_id,user_id,row_number() OVER (PARTITION BY space_id ORDER BY joined_at,user_id)-1 AS slot
  FROM space_members
)
UPDATE space_members m SET portrait_slot=r.slot
FROM ranked r WHERE r.space_id=m.space_id AND r.user_id=m.user_id AND r.slot<64;

CREATE UNIQUE INDEX space_member_portrait_slot ON space_members(space_id,portrait_slot)
  WHERE portrait_slot IS NOT NULL;

-- Older application versions and direct SQL inserts must follow the same
-- admission and allocation rule as the application service.
-- +goose StatementBegin
CREATE FUNCTION misty_assign_space_portrait() RETURNS trigger
LANGUAGE plpgsql SET search_path TO pg_catalog, public, pg_temp AS $$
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
CREATE TRIGGER space_member_assign_portrait BEFORE INSERT OR UPDATE OF space_id,portrait_slot ON space_members
  FOR EACH ROW EXECUTE FUNCTION misty_assign_space_portrait();

-- +goose StatementBegin
CREATE FUNCTION misty_release_space_portrait() RETURNS trigger
LANGUAGE plpgsql SET search_path TO pg_catalog, public, pg_temp AS $$
BEGIN
  UPDATE space_members SET portrait_slot=OLD.portrait_slot
  WHERE space_id=OLD.space_id AND user_id=(
    SELECT user_id FROM space_members WHERE space_id=OLD.space_id AND portrait_slot IS NULL
    ORDER BY joined_at,user_id LIMIT 1 FOR UPDATE
  ) AND portrait_slot IS NULL;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_member_release_portrait AFTER DELETE ON space_members
  FOR EACH ROW WHEN (OLD.portrait_slot IS NOT NULL) EXECUTE FUNCTION misty_release_space_portrait();

-- +goose Down
DROP TRIGGER space_member_release_portrait ON space_members;
DROP FUNCTION misty_release_space_portrait();
DROP TRIGGER space_member_assign_portrait ON space_members;
DROP FUNCTION misty_assign_space_portrait();
DROP INDEX space_member_portrait_slot;
ALTER TABLE space_members DROP COLUMN portrait_slot;
