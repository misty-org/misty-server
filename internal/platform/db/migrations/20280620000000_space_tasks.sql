-- +goose Up
-- A Space's Tasks: projects, and the tasks in them, as Space content beside its chat and files.
-- Every member reads and changes them, and the server can read them. A task is numbered within its
-- project (WEB-31), sits in one of six states, and is given to a member or to one of the Space's
-- agents. Labels belong to the whole Space. Comments and a task's activity stay as long as it does,
-- since space_events lasts a week. Every project is linked to one GitHub repository, fixed once made.
-- Misty holds no GitHub key: each member's own gh reads the repository's pull requests, and their
-- Misty reports them here, where the ones that name a task move it.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_projects (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    key text NOT NULL CHECK (key ~ '^[A-Z][A-Z0-9]{1,4}$'),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 4000),
    next_number bigint NOT NULL DEFAULT 1 CHECK (next_number >= 1),
    position integer NOT NULL DEFAULT 0,
    github_repo text NOT NULL CHECK (github_repo ~ '^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$'),
    created_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    revision bigint NOT NULL DEFAULT 1,
    archived_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (space_id, key)
);
CREATE INDEX space_projects_order ON space_projects(space_id, position, created_at);
CREATE INDEX space_projects_repo ON space_projects(lower(github_repo));
CREATE INDEX space_projects_creator ON space_projects(created_by_user_id) WHERE created_by_user_id IS NOT NULL;

CREATE TABLE space_task_labels (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    tone smallint NOT NULL DEFAULT 0 CHECK (tone BETWEEN 0 AND 7),
    position integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX space_task_labels_name ON space_task_labels(space_id, lower(name));

CREATE TABLE space_tasks (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    number bigint NOT NULL CHECK (number >= 1),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 240),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 20000),
    status text NOT NULL CHECK (status IN ('backlog', 'todo', 'in_progress', 'in_review', 'done', 'canceled')),
    priority text NOT NULL DEFAULT 'none' CHECK (priority IN ('none', 'low', 'medium', 'high', 'urgent')),
    rank text COLLATE "C" NOT NULL CHECK (char_length(rank) BETWEEN 1 AND 64),
    assignee_user_id text REFERENCES users(id) ON DELETE SET NULL,
    assignee_agent_id text NOT NULL DEFAULT '' CHECK (char_length(assignee_agent_id) <= 200),
    agent_thread_id text NOT NULL DEFAULT '' CHECK (char_length(agent_thread_id) <= 200),
    due_on date,
    parent_task_id text REFERENCES space_tasks(id) ON DELETE SET NULL,
    created_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_by_agent_id text NOT NULL DEFAULT '' CHECK (char_length(created_by_agent_id) <= 200),
    revision bigint NOT NULL DEFAULT 1,
    completed_at timestamptz,
    archived_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, number),
    CHECK (assignee_user_id IS NULL OR assignee_agent_id = ''),
    CHECK (parent_task_id IS NULL OR parent_task_id <> id)
);
CREATE INDEX space_tasks_board ON space_tasks(space_id, project_id, status, rank) WHERE archived_at IS NULL;
CREATE INDEX space_tasks_done ON space_tasks(project_id, completed_at DESC) WHERE status IN ('done', 'canceled');
CREATE INDEX space_tasks_assignee ON space_tasks(assignee_user_id) WHERE assignee_user_id IS NOT NULL;
CREATE INDEX space_tasks_creator ON space_tasks(created_by_user_id) WHERE created_by_user_id IS NOT NULL;
CREATE INDEX space_tasks_parent ON space_tasks(parent_task_id) WHERE parent_task_id IS NOT NULL;

CREATE TABLE space_task_label_links (
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    label_id text NOT NULL REFERENCES space_task_labels(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, label_id)
);
CREATE INDEX space_task_label_links_label ON space_task_label_links(label_id);

CREATE TABLE space_task_comments (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 128),
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    author_user_id text REFERENCES users(id) ON DELETE SET NULL,
    author_agent_id text NOT NULL DEFAULT '' CHECK (char_length(author_agent_id) <= 200),
    body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 10000),
    edited_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_task_comments_task ON space_task_comments(task_id, created_at);
CREATE INDEX space_task_comments_author ON space_task_comments(author_user_id) WHERE author_user_id IS NOT NULL;

CREATE TABLE space_task_activity (
    id bigserial PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    actor_user_id text REFERENCES users(id) ON DELETE SET NULL,
    actor_agent_id text NOT NULL DEFAULT '' CHECK (char_length(actor_agent_id) <= 200),
    actor_github text NOT NULL DEFAULT '' CHECK (char_length(actor_github) <= 100),
    kind text NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 40),
    data jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_task_activity_task ON space_task_activity(task_id, id);
CREATE INDEX space_task_activity_actor ON space_task_activity(actor_user_id) WHERE actor_user_id IS NOT NULL;

CREATE TABLE space_task_pull_requests (
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    task_id text NOT NULL REFERENCES space_tasks(id) ON DELETE CASCADE,
    repo text NOT NULL CHECK (char_length(repo) BETWEEN 3 AND 200),
    number integer NOT NULL CHECK (number >= 1),
    url text NOT NULL CHECK (char_length(url) BETWEEN 1 AND 500),
    title text NOT NULL DEFAULT '' CHECK (char_length(title) <= 300),
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'merged', 'closed')),
    draft boolean NOT NULL DEFAULT false,
    branch text NOT NULL DEFAULT '' CHECK (char_length(branch) <= 255),
    author_login text NOT NULL DEFAULT '' CHECK (char_length(author_login) <= 100),
    closes boolean NOT NULL DEFAULT false,
    merged_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (task_id, repo, number)
);
CREATE INDEX space_task_pull_requests_pr ON space_task_pull_requests(repo, number);



ALTER TABLE space_projects ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_projects FORCE ROW LEVEL SECURITY;
CREATE POLICY space_projects_members ON space_projects
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_labels ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_labels FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_labels_members ON space_task_labels
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_tasks FORCE ROW LEVEL SECURITY;
CREATE POLICY space_tasks_members ON space_tasks
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_label_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_label_links FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_label_links_members ON space_task_label_links
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_comments ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_comments FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_comments_members ON space_task_comments
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_activity ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_activity FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_activity_members ON space_task_activity
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());
ALTER TABLE space_task_pull_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_task_pull_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY space_task_pull_requests_members ON space_task_pull_requests
    USING (misty_rls_is_service() OR misty_is_space_member(space_id))
    WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_projects, space_task_labels, space_tasks,
            space_task_label_links, space_task_comments, space_task_activity, space_task_pull_requests TO misty_app;
        GRANT USAGE, SELECT ON SEQUENCE space_task_activity_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE account_controls ADD COLUMN tasks_per_space bigint CHECK (tasks_per_space IS NULL OR tasks_per_space >= 0);

-- Changing or deleting someone else's project, task, comment or label takes tasks.manage, which the
-- roles that moderate a Space's messages hold. The owner holds it without a role, and administrator
-- brings it. An earlier tasks.manage, from the Space apps that were removed, is cleared first.
UPDATE space_roles SET permissions = array_remove(array_remove(permissions, 'tasks.manage'), 'tasks.view'), updated_at = now()
WHERE 'tasks.manage' = ANY(permissions) OR 'tasks.view' = ANY(permissions);
UPDATE space_roles SET permissions = array_append(permissions, 'tasks.manage'), updated_at = now()
WHERE NOT is_default AND 'messages.manage' = ANY(permissions);

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
UPDATE space_roles SET permissions = array_remove(permissions, 'tasks.manage'), updated_at = now()
WHERE 'tasks.manage' = ANY(permissions);
ALTER TABLE account_controls DROP COLUMN IF EXISTS tasks_per_space;
DROP TABLE IF EXISTS space_task_pull_requests;
DROP TABLE IF EXISTS space_task_activity;
DROP TABLE IF EXISTS space_task_comments;
DROP TABLE IF EXISTS space_task_label_links;
DROP TABLE IF EXISTS space_tasks;
DROP TABLE IF EXISTS space_task_labels;
DROP TABLE IF EXISTS space_projects;
