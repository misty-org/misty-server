-- +goose Up
-- Leaving a Space, removing a member, transferring ownership and deleting an account all ran
-- triggers that still read tables 20281027000000 dropped, so every one of them failed.
SELECT set_config('app.rls_mode', 'service', true);

DROP TRIGGER IF EXISTS space_member_revoke_agent_execution ON space_members;
DROP FUNCTION IF EXISTS misty_member_revoke_agent_execution();
DROP TRIGGER IF EXISTS space_agent_removed_keeps_singles ON space_agents;
DROP FUNCTION IF EXISTS misty_space_agent_removed_keeps_singles();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION guard_personal_space() RETURNS trigger
LANGUAGE plpgsql SET search_path TO 'pg_catalog', 'public', 'pg_temp' AS $$
BEGIN
  IF OLD.is_personal AND (NOT NEW.is_personal OR NEW.owner_user_id <> OLD.owner_user_id) THEN
    RAISE EXCEPTION 'personal space ownership is fixed' USING ERRCODE='42501';
  END IF;
  IF NEW.is_personal AND NOT OLD.is_personal AND (
    NOT EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id=NEW.owner_user_id AND role='owner')
    OR EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id<>NEW.owner_user_id)
    OR EXISTS (SELECT FROM space_invitations WHERE space_id=NEW.id AND consumed_at IS NULL AND revoked_at IS NULL AND expires_at>now())
    OR EXISTS (SELECT FROM space_join_requests WHERE space_id=NEW.id)
  ) THEN
    RAISE EXCEPTION 'space is not private' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

UPDATE space_roles SET permissions = ARRAY(
    SELECT p FROM unnest(permissions) WITH ORDINALITY AS t(p, n)
    WHERE p NOT IN ('studio.view', 'ask.run', 'agents.make', 'agents.approve', 'channels.create_single')
    ORDER BY n),
  updated_at = now()
WHERE permissions && ARRAY['studio.view', 'ask.run', 'agents.make', 'agents.approve', 'channels.create_single']::text[];

UPDATE space_conversation_overwrites
SET allow = array_remove(allow, 'agents.approve'), deny = array_remove(deny, 'agents.approve')
WHERE 'agents.approve' = ANY(allow) OR 'agents.approve' = ANY(deny);

-- +goose Down
SELECT 1;
