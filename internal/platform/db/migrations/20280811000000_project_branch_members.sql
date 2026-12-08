-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE project_branch_members (
    project_id text NOT NULL,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main'),
    user_id text NOT NULL,
    added_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, branch, user_id),
    FOREIGN KEY (project_id, user_id) REFERENCES project_members(project_id, user_id) ON DELETE CASCADE
);
CREATE INDEX project_branch_members_user ON project_branch_members(project_id, user_id);

CREATE TABLE project_branch_join_requests (
    project_id text NOT NULL,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200 AND branch <> 'main'),
    user_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, branch, user_id),
    FOREIGN KEY (project_id, user_id) REFERENCES project_members(project_id, user_id) ON DELETE CASCADE
);

CREATE TABLE project_branch_permissions (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (char_length(role) BETWEEN 1 AND 80),
    allow text[] NOT NULL DEFAULT '{}',
    deny text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (project_id, role)
);

CREATE TABLE project_branch_rules (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    pattern text NOT NULL CHECK (octet_length(pattern) BETWEEN 1 AND 200),
    role text NOT NULL CHECK (char_length(role) BETWEEN 1 AND 80),
    allow text[] NOT NULL DEFAULT '{}',
    deny text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (project_id, pattern, role)
);

ALTER TABLE project_rules ADD COLUMN branch_rules_revision bigint NOT NULL DEFAULT 1;
ALTER TABLE project_rules ADD COLUMN branch_rules_set boolean NOT NULL DEFAULT false;

INSERT INTO project_branch_members(project_id, branch, user_id)
SELECT b.project_id, b.branch, b.owner_user_id
FROM project_branches b
JOIN project_members m ON m.project_id = b.project_id AND m.user_id = b.owner_user_id
WHERE b.owner_user_id IS NOT NULL AND b.branch <> 'main'
ON CONFLICT DO NOTHING;

INSERT INTO project_branch_members(project_id, branch, user_id)
SELECT DISTINCT l.project_id, l.branch, l.user_id
FROM project_live_updates l
JOIN project_members m ON m.project_id = l.project_id AND m.user_id = l.user_id
JOIN users u ON u.id = l.user_id
WHERE l.branch <> 'main' AND split_part(l.branch, '/', 1) = u.username
ON CONFLICT DO NOTHING;

-- +goose StatementBegin
DO $$
DECLARE name text;
BEGIN
    FOREACH name IN ARRAY ARRAY['project_branch_members', 'project_branch_join_requests', 'project_branch_permissions', 'project_branch_rules'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', name);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', name);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())', name || '_service', name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', name);
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
ALTER TABLE project_rules DROP COLUMN IF EXISTS branch_rules_set;
ALTER TABLE project_rules DROP COLUMN IF EXISTS branch_rules_revision;
DROP TABLE IF EXISTS project_branch_rules, project_branch_permissions, project_branch_join_requests, project_branch_members;
