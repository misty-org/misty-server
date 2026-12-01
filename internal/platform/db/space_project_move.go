package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

var ErrProjectHasOutsideLinks = errors.New("project tasks are linked to tasks in other projects")
var ErrProjectHasFiles = errors.New("project tasks have files attached")
var ErrProjectKeyTaken = errors.New("the other space already has a project with this key")

var projectMoveTables = []string{
	"space_task_comments", "space_task_activity", "space_task_pull_requests", "space_task_links",
	"space_task_field_values", "space_task_time_entries", "space_task_issues",
}

var projectSetupTables = []string{
	"space_project_setups", "space_project_columns", "space_project_fields", "space_project_rules",
}

func (db *Database) MoveSpaceProject(ctx context.Context, userID, spaceID, projectID, targetSpaceID string) (*SpaceProject, error) {
	targetSpaceID = strings.TrimSpace(targetSpaceID)
	if targetSpaceID == "" || targetSpaceID == spaceID {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceProject
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		targetAccess, err := memberAccessTx(ctx, tx, targetSpaceID, userID)
		if err != nil {
			return err
		}
		first, second := spaceID, targetSpaceID
		if second < first {
			first, second = second, first
		}
		for _, id := range []string{first, second} {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+id); err != nil {
				return err
			}
		}
		var creator, key string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,''),key FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, projectID).Scan(&creator, &key)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-tasks:"+targetSpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT id FROM space_tasks WHERE project_id=$1 ORDER BY id FOR UPDATE`, projectID); err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, access, userID, projectID); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_projects WHERE space_id=$1 AND key=$2)`, targetSpaceID, key).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrProjectKeyTaken
		}
		var projects int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_projects WHERE space_id=$1`, targetSpaceID).Scan(&projects); err != nil {
			return err
		}
		if projects >= maxSpaceProjects {
			return ErrSpaceLimit
		}
		if err := requireRoomForProjectTx(ctx, tx, projectID, targetSpaceID); err != nil {
			return err
		}
		var outside bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_task_relations r
			JOIN space_tasks a ON a.id=r.source_task_id JOIN space_tasks b ON b.id=r.target_task_id
			WHERE r.space_id=$2 AND (a.project_id=$1) <> (b.project_id=$1))`, projectID, spaceID).Scan(&outside); err != nil {
			return err
		}
		if outside {
			return ErrProjectHasOutsideLinks
		}
		var files bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_message_attachments a JOIN space_tasks t ON t.id=a.task_id WHERE t.project_id=$1)`,
			projectID).Scan(&files); err != nil {
			return err
		}
		if files {
			return ErrProjectHasFiles
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET parent_task_id=NULL WHERE project_id=$1
			AND parent_task_id IN (SELECT id FROM space_tasks WHERE project_id<>$1)`, projectID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET parent_task_id=NULL WHERE project_id<>$1
			AND parent_task_id IN (SELECT id FROM space_tasks WHERE project_id=$1)`, projectID); err != nil {
			return err
		}
		if err := moveProjectLabelsTx(ctx, tx, projectID, targetSpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET assignee_user_id=NULL WHERE project_id=$1 AND assignee_user_id IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM space_members m WHERE m.space_id=$2 AND m.user_id=space_tasks.assignee_user_id)`, projectID, targetSpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET assignee_agent_id='',agent_thread_id='' WHERE project_id=$1`, projectID); err != nil {
			return err
		}
		for _, table := range projectMoveTables {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET space_id=$2 WHERE task_id IN (SELECT id FROM space_tasks WHERE project_id=$1)`,
				projectID, targetSpaceID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_task_relations SET space_id=$2
			WHERE source_task_id IN (SELECT id FROM space_tasks WHERE project_id=$1)`, projectID, targetSpaceID); err != nil {
			return err
		}
		for _, table := range projectSetupTables {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET space_id=$2 WHERE project_id=$1`, projectID, targetSpaceID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_members WHERE project_id=$1
			AND NOT EXISTS(SELECT 1 FROM space_members m WHERE m.space_id=$2 AND m.user_id=space_project_members.user_id)`, projectID, targetSpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_project_members SET space_id=$2,created_at=now() WHERE project_id=$1`, projectID, targetSpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_members(project_id,space_id,user_id)
			SELECT $1,$2,$3 WHERE EXISTS(SELECT 1 FROM space_project_setups WHERE project_id=$1 AND access='picked') ON CONFLICT DO NOTHING`,
			projectID, targetSpaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET space_id=$2,revision=revision+1,updated_at=now() WHERE project_id=$1`, projectID, targetSpaceID); err != nil {
			return err
		}
		if err := unassignOutsidersTx(ctx, tx, targetSpaceID, projectID, taskActor{userID: userID}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET space_id=$2,
			position=(SELECT COALESCE(max(position)+1,0) FROM space_projects WHERE space_id=$2),
			revision=revision+1,updated_at=now() WHERE id=$1`, projectID, targetSpaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "project.removed", projectID, map[string]any{"project_id": projectID}); err != nil {
			return err
		}
		if out, err = spaceProjectTx(ctx, tx, targetAccess, userID, targetSpaceID, projectID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, targetSpaceID, userID, "project.created", projectID, map[string]any{"project_id": projectID, "revision": out.Revision})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func requireRoomForProjectTx(ctx context.Context, tx *sql.Tx, projectID, targetSpaceID string) error {
	var ownerID string
	if err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM spaces WHERE id=$1`, targetSpaceID).Scan(&ownerID); err != nil {
		return err
	}
	limits, _, err := accountControlsTx(ctx, tx, ownerID)
	if err != nil || limits.TasksPerSpace == nil {
		return err
	}
	var have, moving int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND archived_at IS NULL`, targetSpaceID).Scan(&have); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_tasks WHERE project_id=$1 AND archived_at IS NULL`, projectID).Scan(&moving); err != nil {
		return err
	}
	if have+moving > *limits.TasksPerSpace {
		return ErrSpaceTaskLimit
	}
	return nil
}

func moveProjectLabelsTx(ctx context.Context, tx *sql.Tx, projectID, targetSpaceID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT l.id,l.name,l.tone FROM space_task_label_links k
		JOIN space_task_labels l ON l.id=k.label_id JOIN space_tasks t ON t.id=k.task_id WHERE t.project_id=$1`, projectID)
	if err != nil {
		return err
	}
	type label struct {
		id, name string
		tone     int
	}
	var used []label
	for rows.Next() {
		var item label
		if err := rows.Scan(&item.id, &item.name, &item.tone); err != nil {
			rows.Close()
			return err
		}
		used = append(used, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range used {
		var target string
		err := tx.QueryRowContext(ctx, `SELECT id FROM space_task_labels WHERE space_id=$1 AND lower(name)=lower($2)`, targetSpaceID, item.name).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_labels WHERE space_id=$1`, targetSpaceID).Scan(&count); err != nil {
				return err
			}
			if count >= maxSpaceTaskLabels {
				if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_label_links WHERE label_id=$1
					AND task_id IN (SELECT id FROM space_tasks WHERE project_id=$2)`, item.id, projectID); err != nil {
					return err
				}
				continue
			}
			target = "space_task_label_" + uuid.NewString()
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_labels(id,space_id,name,tone,position) VALUES($1,$2,$3,$4,$5)`,
				target, targetSpaceID, item.name, item.tone, count); err != nil {
				return err
			}
			if _, err := recordSpaceEventTx(ctx, tx, targetSpaceID, "", "task_label.created", target, map[string]any{"label_id": target}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_task_label_links SET label_id=$3,space_id=$4 WHERE label_id=$1
			AND task_id IN (SELECT id FROM space_tasks WHERE project_id=$2)`, item.id, projectID, target, targetSpaceID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE space_task_label_links SET space_id=$2 WHERE task_id IN (SELECT id FROM space_tasks WHERE project_id=$1)`,
		projectID, targetSpaceID)
	return err
}

func (db *Database) ReorderSpaceProjects(ctx context.Context, userID, spaceID string, ids []string) error {
	if len(ids) == 0 || len(ids) > maxSpaceProjects {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
			return err
		}
		seen := map[string]bool{}
		for position, id := range ids {
			if seen[id] || hidden[id] {
				return ErrSpaceInvalid
			}
			seen[id] = true
			result, err := tx.ExecContext(ctx, `UPDATE space_projects SET position=$3,revision=revision+1,updated_at=now() WHERE space_id=$1 AND id=$2 AND position<>$3`,
				spaceID, id, position)
			if err != nil {
				return err
			}
			if changed, _ := result.RowsAffected(); changed == 0 {
				continue
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "project.updated", id, map[string]any{"project_id": id}); err != nil {
				return err
			}
		}
		return nil
	})
}
