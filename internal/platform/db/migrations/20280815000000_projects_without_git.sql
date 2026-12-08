-- +goose Up
-- Projects without Git (misty/docs/plans/refocus.md, §3.1 and §4.4). A Project is its members, tasks, agents, memory
-- and artifacts: its remote, live branches, branch members and rules, comments on lines, sealed presence lines and the
-- board rules that moved tasks on branch events go. The bytes of live blobs stop counting against their Spaces.
-- account_devices.endpoint_id stays as each computer's Ed25519 public key, which device trust checks signatures with;
-- no computer passes its addresses any more.
SELECT set_config('app.rls_mode', 'service', true);

UPDATE space_storage_usage u SET used_bytes = GREATEST(u.used_bytes - gone.bytes, 0)
FROM (
    SELECT p.space_id, sum(b.byte_size) AS bytes FROM project_live_blobs b
    JOIN space_projects p ON p.id = b.project_id GROUP BY p.space_id
) gone
WHERE u.space_id = gone.space_id;

DROP TABLE IF EXISTS project_live_blobs, project_live_snapshots, project_live_updates, project_live_presence;
DROP TABLE IF EXISTS project_branch_comments, project_branch_join_requests, project_branch_members,
    project_branch_permissions, project_branch_rules;
DROP TABLE IF EXISTS project_rules;
DROP TABLE IF EXISTS space_project_rules;
ALTER TABLE space_projects DROP COLUMN IF EXISTS remote_url;

-- +goose Down
SELECT 1;
