-- +goose Up
-- Projects on their owner's remote (misty/docs/plans/project-remotes.md). A Project's repository is a git remote its
-- owner keeps on a host of their own; the server hosts no git. Encrypted packs, signed branch updates, approvals,
-- merge rules and the mirror go, and so does Personal's default Project. A Project keeps the address of its remote,
-- changed only by its owner, and branches belong to nobody: any name git takes for a branch is one, "main" included.
SELECT set_config('app.rls_mode', 'service', true);

UPDATE space_storage_usage u SET used_bytes = GREATEST(u.used_bytes - gone.bytes, 0)
FROM (
    SELECT p.space_id, sum(k.byte_size) AS bytes FROM project_repo_packs k
    JOIN space_projects p ON p.id = k.project_id GROUP BY p.space_id
) gone
WHERE u.space_id = gone.space_id;
UPDATE space_storage_usage u SET used_bytes = GREATEST(u.used_bytes - gone.bytes, 0)
FROM (
    SELECT p.space_id, sum(b.byte_size) AS bytes FROM project_live_blobs b
    JOIN space_projects p ON p.id = b.project_id WHERE p.is_default GROUP BY p.space_id
) gone
WHERE u.space_id = gone.space_id;

DROP TABLE IF EXISTS project_branch_approvals;
DROP TABLE IF EXISTS project_branch_updates;
DROP TABLE IF EXISTS project_branches;
DROP TABLE IF EXISTS project_repo_state;
DROP TABLE IF EXISTS project_repo_packs;

ALTER TABLE project_rules DROP COLUMN IF EXISTS approvals_required;
ALTER TABLE project_rules DROP COLUMN IF EXISTS members_may_merge;
ALTER TABLE project_rules DROP COLUMN IF EXISTS mirror_url;

DELETE FROM space_projects WHERE is_default;
DROP INDEX IF EXISTS space_projects_one_default;
ALTER TABLE space_projects DROP COLUMN IF EXISTS is_default;
ALTER TABLE space_projects ADD COLUMN remote_url text NOT NULL DEFAULT '' CHECK (octet_length(remote_url) <= 2048);

ALTER TABLE project_branch_members DROP CONSTRAINT IF EXISTS project_branch_members_branch_check;
ALTER TABLE project_branch_members ADD CONSTRAINT project_branch_members_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200);
ALTER TABLE project_branch_join_requests DROP CONSTRAINT IF EXISTS project_branch_join_requests_branch_check;
ALTER TABLE project_branch_join_requests ADD CONSTRAINT project_branch_join_requests_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200);
ALTER TABLE project_live_blobs DROP CONSTRAINT IF EXISTS project_live_blobs_branch_check;
ALTER TABLE project_live_blobs ADD CONSTRAINT project_live_blobs_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200);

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

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DELETE FROM project_live_blobs WHERE branch = 'main';
DELETE FROM project_branch_join_requests WHERE branch = 'main';
DELETE FROM project_branch_members WHERE branch = 'main';
ALTER TABLE project_live_blobs DROP CONSTRAINT IF EXISTS project_live_blobs_branch_check;
ALTER TABLE project_live_blobs ADD CONSTRAINT project_live_blobs_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main');
ALTER TABLE project_branch_join_requests DROP CONSTRAINT IF EXISTS project_branch_join_requests_branch_check;
ALTER TABLE project_branch_join_requests ADD CONSTRAINT project_branch_join_requests_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main');
ALTER TABLE project_branch_members DROP CONSTRAINT IF EXISTS project_branch_members_branch_check;
ALTER TABLE project_branch_members ADD CONSTRAINT project_branch_members_branch_check CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main');

ALTER TABLE space_projects DROP COLUMN IF EXISTS remote_url;
ALTER TABLE space_projects ADD COLUMN is_default boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX space_projects_one_default ON space_projects(space_id) WHERE is_default;

ALTER TABLE project_rules ADD COLUMN approvals_required integer NOT NULL DEFAULT 0 CHECK (approvals_required BETWEEN 0 AND 10);
ALTER TABLE project_rules ADD COLUMN members_may_merge boolean NOT NULL DEFAULT false;
ALTER TABLE project_rules ADD COLUMN mirror_url text NOT NULL DEFAULT '' CHECK (octet_length(mirror_url) <= 500);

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

CREATE TABLE project_branch_approvals (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    source_branch text NOT NULL CHECK (octet_length(source_branch) BETWEEN 1 AND 200),
    source_hash bytea NOT NULL CHECK (octet_length(source_hash) = 32),
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id text NOT NULL CHECK (octet_length(device_id) BETWEEN 1 AND 200),
    record bytea NOT NULL CHECK (octet_length(record) BETWEEN 1 AND 4096),
    signature bytea NOT NULL CHECK (octet_length(signature) = 64),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, source_branch, source_hash, user_id)
);
CREATE INDEX project_branch_approvals_user ON project_branch_approvals(user_id);

ALTER TABLE project_repo_packs ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_repo_packs FORCE ROW LEVEL SECURITY;
ALTER TABLE project_repo_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_repo_state FORCE ROW LEVEL SECURITY;
ALTER TABLE project_branches ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branches FORCE ROW LEVEL SECURITY;
ALTER TABLE project_branch_updates ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branch_updates FORCE ROW LEVEL SECURITY;
ALTER TABLE project_branch_approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branch_approvals FORCE ROW LEVEL SECURITY;
CREATE POLICY project_repo_packs_read ON project_repo_packs
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_repo_state_service ON project_repo_state
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_branches_read ON project_branches
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_branch_updates_read ON project_branch_updates
    USING (misty_rls_is_service() OR misty_is_project_member(project_id)) WITH CHECK (misty_rls_is_service());
CREATE POLICY project_branch_approvals_service ON project_branch_approvals
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_repo_packs, project_repo_state, project_branches,
            project_branch_updates, project_branch_approvals TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

INSERT INTO space_projects(id,space_id,name,key,description,position,created_by_user_id,is_default)
    SELECT 'space_project_' || gen_random_uuid()::text, s.id, 'Personal', 'ME', '', 0, s.owner_user_id, true
    FROM spaces s WHERE s.is_default AND s.lifecycle_state = 'active'
      AND NOT EXISTS (SELECT 1 FROM space_projects p WHERE p.space_id = s.id AND p.key = 'ME');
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
