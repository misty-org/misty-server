-- +goose Up
-- Projects as encrypted Git repositories (misty/docs/plans/projects-redesign.md, step 1).
-- A Project's members are its access and its encryption group: joining a Space opens no Project.
-- The server keeps each Project's Git objects only as encrypted packs, content-addressed by the SHA-256 of their
-- ciphertext, and an append-only log of branch updates, each signed by a member's confirmed device. It checks
-- every update against the Project's rules from its branch name, signer and approvals, never from its contents.
-- It is a fresh start: every Project, with its tasks, and every agent is deleted, and Projects lose their GitHub link,
-- their Space-wide visibility setting and the pull requests and issues mirrored into their tasks.
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM space_projects;
DELETE FROM space_agents;
DELETE FROM space_artifacts;
ALTER TABLE space_artifacts ADD CONSTRAINT space_artifacts_project_fk FOREIGN KEY (project_id) REFERENCES space_projects(id) ON DELETE CASCADE;
ALTER TABLE space_agents ADD COLUMN project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE;
CREATE INDEX space_agents_project ON space_agents(project_id);

ALTER TABLE space_projects DROP COLUMN github_repo;
ALTER TABLE space_projects ADD COLUMN is_default boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX space_projects_one_default ON space_projects(space_id) WHERE is_default;
DROP TABLE IF EXISTS space_project_members;
DROP TABLE IF EXISTS space_task_pull_requests;
DROP TABLE IF EXISTS space_task_issues;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS access;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS issue_sync;
ALTER TABLE space_project_setups DROP COLUMN IF EXISTS issue_sync_since;
ALTER TABLE space_task_activity DROP COLUMN IF EXISTS actor_github;
DELETE FROM space_project_rules;
ALTER TABLE space_project_rules DROP CONSTRAINT IF EXISTS space_project_rules_event_check;
ALTER TABLE space_project_rules ADD CONSTRAINT space_project_rules_event_check CHECK (event IN ('branch_opened', 'branch_merged'));

ALTER TABLE account_devices ADD COLUMN confirmed_at timestamptz;

CREATE TABLE project_key_state (
    project_id text PRIMARY KEY REFERENCES space_projects(id) ON DELETE CASCADE,
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    min_epoch bigint NOT NULL DEFAULT 0 CHECK (min_epoch >= 0),
    rotation_pending boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE project_members (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role text NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    added_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id)
);
CREATE INDEX project_members_user ON project_members(user_id, space_id);

CREATE TABLE project_rules (
    project_id text PRIMARY KEY REFERENCES space_projects(id) ON DELETE CASCADE,
    approvals_required integer NOT NULL DEFAULT 0 CHECK (approvals_required BETWEEN 0 AND 10),
    members_may_merge boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE project_repo_packs (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    pack_id text NOT NULL CHECK (pack_id ~ '^[0-9a-f]{64}$'),
    seq bigint NOT NULL CHECK (seq >= 1),
    byte_size bigint NOT NULL CHECK (byte_size > 0),
    object_key text NOT NULL,
    uploaded_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    device_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, pack_id),
    UNIQUE (project_id, seq)
);

CREATE TABLE project_repo_state (
    project_id text PRIMARY KEY REFERENCES space_projects(id) ON DELETE CASCADE,
    next_pack_seq bigint NOT NULL DEFAULT 1,
    next_update_seq bigint NOT NULL DEFAULT 1,
    byte_size bigint NOT NULL DEFAULT 0
);

CREATE TABLE project_branches (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200),
    owner_user_id text REFERENCES users(id) ON DELETE SET NULL,
    head_hash bytea NOT NULL CHECK (octet_length(head_hash) = 32),
    seq bigint NOT NULL CHECK (seq >= 1),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, branch)
);

CREATE TABLE project_branch_updates (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    log_seq bigint NOT NULL CHECK (log_seq >= 1),
    branch text NOT NULL,
    branch_seq bigint NOT NULL CHECK (branch_seq >= 1),
    update_hash bytea NOT NULL CHECK (octet_length(update_hash) = 32),
    record bytea NOT NULL CHECK (octet_length(record) <= 65536),
    signature bytea NOT NULL CHECK (octet_length(signature) = 64),
    user_id text NOT NULL,
    device_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, log_seq),
    UNIQUE (project_id, branch, branch_seq)
);

INSERT INTO space_projects(id,space_id,name,key,description,position,created_by_user_id,is_default)
    SELECT 'space_project_' || gen_random_uuid()::text, s.id, 'Personal', 'ME', '', 0, s.owner_user_id, true
    FROM spaces s WHERE s.is_default AND s.lifecycle_state = 'active';
INSERT INTO project_members(project_id,space_id,user_id,role,added_by_user_id)
    SELECT p.id, p.space_id, p.created_by_user_id, 'admin', p.created_by_user_id FROM space_projects p WHERE p.is_default;
INSERT INTO project_rules(project_id) SELECT id FROM space_projects WHERE is_default;
INSERT INTO project_key_state(project_id) SELECT id FROM space_projects WHERE is_default;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_ensure_personal_space(target_user_id text)
 RETURNS text
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET row_security TO 'off'
AS $function$
DECLARE
  existing text;
  owner_username text;
  new_space_id text := 'space_' || gen_random_uuid()::text;
  new_domain_id text := 'sd_' || gen_random_uuid()::text;
  new_project_id text := 'space_project_' || gen_random_uuid()::text;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('spaces:owner:' || target_user_id));
  SELECT id INTO existing FROM spaces
    WHERE owner_user_id=target_user_id AND is_default AND lifecycle_state='active';
  IF existing IS NOT NULL THEN
    RETURN existing;
  END IF;
  SELECT NULLIF(btrim(username), '') INTO owner_username
    FROM users WHERE id=target_user_id AND lifecycle_state='active';
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  INSERT INTO security_domains(id,kind,owner_user_id,space_id) VALUES(new_domain_id,'space',target_user_id,new_space_id);
  INSERT INTO spaces(id,owner_user_id,name,security_domain_id,is_default)
    VALUES(new_space_id,target_user_id,COALESCE(owner_username || '''s Space','Personal Space'),new_domain_id,TRUE);
  INSERT INTO space_storage_usage(space_id) VALUES(new_space_id);
  INSERT INTO space_members(space_id,user_id,role) VALUES(new_space_id,target_user_id,'owner');
  INSERT INTO space_projects(id,space_id,name,key,description,position,created_by_user_id,is_default)
    VALUES(new_project_id,new_space_id,'Personal','ME','',0,target_user_id,TRUE);
  INSERT INTO project_members(project_id,space_id,user_id,role,added_by_user_id)
    VALUES(new_project_id,new_space_id,target_user_id,'admin',target_user_id);
  INSERT INTO project_rules(project_id) VALUES(new_project_id);
  INSERT INTO project_key_state(project_id) VALUES(new_project_id);
  RETURN new_space_id;
END $function$;
-- +goose StatementEnd

ALTER TABLE project_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_members FORCE ROW LEVEL SECURITY;
ALTER TABLE project_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_rules FORCE ROW LEVEL SECURITY;
ALTER TABLE project_repo_packs ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_repo_packs FORCE ROW LEVEL SECURITY;
ALTER TABLE project_key_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_key_state FORCE ROW LEVEL SECURITY;
ALTER TABLE project_repo_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_repo_state FORCE ROW LEVEL SECURITY;
ALTER TABLE project_branches ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branches FORCE ROW LEVEL SECURITY;
ALTER TABLE project_branch_updates ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branch_updates FORCE ROW LEVEL SECURITY;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_is_project_member(candidate_project_id text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT EXISTS (SELECT 1 FROM project_members m
        JOIN space_members s ON s.space_id = m.space_id AND s.user_id = m.user_id
        WHERE m.project_id = candidate_project_id AND m.user_id = public.misty_rls_user_id())
$$;
-- +goose StatementEnd

CREATE POLICY project_members_read ON project_members
    USING (misty_rls_is_service() OR misty_is_project_member(project_id) OR user_id = misty_rls_user_id())
    WITH CHECK (misty_rls_is_service());
CREATE POLICY project_rules_read ON project_rules
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_repo_packs_read ON project_repo_packs
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_key_state_read ON project_key_state
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_repo_state_service ON project_repo_state
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_branches_read ON project_branches
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_branch_updates_read ON project_branch_updates
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_members, project_rules, project_key_state, project_repo_packs,
            project_repo_state, project_branches, project_branch_updates TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_ensure_personal_space(target_user_id text)
 RETURNS text
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET row_security TO 'off'
AS $function$
DECLARE
  existing text;
  owner_username text;
  new_space_id text := 'space_' || gen_random_uuid()::text;
  new_domain_id text := 'sd_' || gen_random_uuid()::text;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('spaces:owner:' || target_user_id));
  SELECT id INTO existing FROM spaces
    WHERE owner_user_id=target_user_id AND is_default AND lifecycle_state='active';
  IF existing IS NOT NULL THEN
    RETURN existing;
  END IF;
  SELECT NULLIF(btrim(username), '') INTO owner_username
    FROM users WHERE id=target_user_id AND lifecycle_state='active';
  IF NOT FOUND THEN
    RETURN NULL;
  END IF;
  INSERT INTO security_domains(id,kind,owner_user_id,space_id) VALUES(new_domain_id,'space',target_user_id,new_space_id);
  INSERT INTO spaces(id,owner_user_id,name,security_domain_id,is_default)
    VALUES(new_space_id,target_user_id,COALESCE(owner_username || '''s Space','Personal Space'),new_domain_id,TRUE);
  INSERT INTO space_storage_usage(space_id) VALUES(new_space_id);
  INSERT INTO space_members(space_id,user_id,role) VALUES(new_space_id,target_user_id,'owner');
  RETURN new_space_id;
END $function$;
-- +goose StatementEnd
DROP TABLE IF EXISTS project_branch_updates, project_branches, project_repo_state, project_repo_packs,
    project_key_state, project_rules, project_members;
DROP INDEX IF EXISTS space_projects_one_default;
ALTER TABLE space_projects DROP COLUMN IF EXISTS is_default;
DROP FUNCTION IF EXISTS misty_is_project_member(text);
ALTER TABLE account_devices DROP COLUMN IF EXISTS confirmed_at;
