-- +goose Up
ALTER TABLE spaces ADD COLUMN is_personal boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT personal_space_no_guests CHECK (NOT is_personal OR NOT guest_links_enabled);
CREATE UNIQUE INDEX one_personal_space_per_owner ON spaces(owner_user_id) WHERE is_personal;

-- +goose StatementBegin
CREATE FUNCTION guard_personal_space() RETURNS trigger
LANGUAGE plpgsql SET search_path TO pg_catalog, public, pg_temp AS $$
BEGIN
  IF OLD.is_personal AND (NOT NEW.is_personal OR NEW.owner_user_id <> OLD.owner_user_id) THEN
    RAISE EXCEPTION 'personal space ownership is fixed' USING ERRCODE='42501';
  END IF;
  IF NEW.is_personal AND NOT OLD.is_personal AND (
    NOT EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id=NEW.owner_user_id AND role='owner')
    OR EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id<>NEW.owner_user_id)
    OR EXISTS (SELECT FROM space_invitations WHERE space_id=NEW.id AND consumed_at IS NULL AND revoked_at IS NULL AND expires_at>now())
    OR EXISTS (SELECT FROM space_join_requests WHERE space_id=NEW.id)
    OR EXISTS (SELECT FROM space_guest_links WHERE space_id=NEW.id AND revoked_at IS NULL AND expires_at>now())
  ) THEN
    RAISE EXCEPTION 'space is not private' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER guard_personal_space BEFORE UPDATE OF is_personal,owner_user_id ON spaces
  FOR EACH ROW EXECUTE FUNCTION guard_personal_space();

-- +goose StatementBegin
CREATE FUNCTION guard_personal_space_access() RETURNS trigger
LANGUAGE plpgsql SET search_path TO pg_catalog, public, pg_temp AS $$
DECLARE
  target spaces%ROWTYPE;
BEGIN
  SELECT * INTO target FROM spaces WHERE id=NEW.space_id FOR SHARE;
  IF target.is_personal THEN
    IF TG_TABLE_NAME='space_members' THEN
      IF NEW.user_id=target.owner_user_id AND NEW.role='owner' THEN RETURN NEW; END IF;
    END IF;
    RAISE EXCEPTION 'personal spaces are owner only' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER personal_space_members BEFORE INSERT OR UPDATE OF space_id,user_id,role ON space_members
  FOR EACH ROW EXECUTE FUNCTION guard_personal_space_access();
CREATE TRIGGER personal_space_invites BEFORE INSERT OR UPDATE OF space_id,expires_at,revoked_at,consumed_at ON space_invitations
  FOR EACH ROW WHEN (NEW.revoked_at IS NULL AND NEW.consumed_at IS NULL)
  EXECUTE FUNCTION guard_personal_space_access();
CREATE TRIGGER personal_space_joins BEFORE INSERT OR UPDATE OF space_id ON space_join_requests
  FOR EACH ROW EXECUTE FUNCTION guard_personal_space_access();
CREATE TRIGGER personal_space_guest_links BEFORE INSERT OR UPDATE OF space_id,expires_at,revoked_at ON space_guest_links
  FOR EACH ROW WHEN (NEW.revoked_at IS NULL) EXECUTE FUNCTION guard_personal_space_access();

-- +goose Down
DROP TRIGGER personal_space_guest_links ON space_guest_links;
DROP TRIGGER personal_space_joins ON space_join_requests;
DROP TRIGGER personal_space_invites ON space_invitations;
DROP TRIGGER personal_space_members ON space_members;
DROP FUNCTION guard_personal_space_access();
DROP TRIGGER guard_personal_space ON spaces;
DROP FUNCTION guard_personal_space();
DROP INDEX one_personal_space_per_owner;
ALTER TABLE spaces DROP COLUMN is_personal;
