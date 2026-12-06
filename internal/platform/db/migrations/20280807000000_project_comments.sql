-- +goose Up
-- Comments on a branch's lines and the Project's mirror (misty/docs/plans/projects-redesign.md, step 6). A comment is
-- sealed with the Project's key, its file, line and words inside the ciphertext and its branch and the comment it
-- answers bound as associated data, so the server keeps bytes it can't read or move. Only the Project's members read
-- or write them, under the current key. A mirror is only the address a member's own computer pushes to with their
-- own Git sign-in; the server never holds a provider's key.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE project_rules ADD COLUMN mirror_url text NOT NULL DEFAULT '' CHECK (octet_length(mirror_url) <= 500);

CREATE TABLE project_branch_comments (
    id bigserial PRIMARY KEY,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    branch text NOT NULL CHECK (octet_length(branch) BETWEEN 1 AND 200),
    reply_to bigint REFERENCES project_branch_comments(id) ON DELETE RESTRICT,
    author_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 1 AND 16384),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX project_branch_comments_branch ON project_branch_comments(project_id, branch, id);
CREATE INDEX project_branch_comments_reply ON project_branch_comments(reply_to);
CREATE INDEX project_branch_comments_author ON project_branch_comments(author_user_id);

ALTER TABLE project_branch_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_branch_comments FORCE ROW LEVEL SECURITY;
CREATE POLICY project_branch_comments_service ON project_branch_comments
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON project_branch_comments TO misty_app;
        GRANT USAGE ON SEQUENCE project_branch_comments_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS project_branch_comments;
ALTER TABLE project_rules DROP COLUMN IF EXISTS mirror_url;
