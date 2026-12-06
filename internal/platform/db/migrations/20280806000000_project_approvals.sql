-- +goose Up
-- Approvals for merging into main (misty/docs/plans/projects-redesign.md, step 6). A reviewer's device signs an
-- approval of one branch at one head of its update chain; the merging member's device collects the current ones and
-- puts them in its signed update of main, where the server checks them again. An approval names the chain's head,
-- never code, and counts only while that head is still the branch's.
SELECT set_config('app.rls_mode', 'service', true);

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

ALTER TABLE project_branch_approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branch_approvals FORCE ROW LEVEL SECURITY;
CREATE POLICY project_branch_approvals_service ON project_branch_approvals USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_branch_approvals TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_branch_approvals;
