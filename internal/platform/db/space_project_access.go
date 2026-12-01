package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lib/pq"
)

const (
	ProjectAccessEveryone = "everyone"
	ProjectAccessPicked   = "picked"
)

const maxProjectMembers = 1000

const pickedMemberSQL = `EXISTS(SELECT 1 FROM space_project_members pm
	JOIN space_members m ON m.space_id=pm.space_id AND m.user_id=pm.user_id AND m.joined_at<=pm.created_at
	WHERE pm.project_id=ps.project_id AND pm.user_id=$2)`

func seesEveryProject(access *memberAccess) bool {
	return access.owner || access.base.Has(PermissionTasksManage)
}

func hiddenProjectsTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, spaceID string) (map[string]bool, error) {
	hidden := map[string]bool{}
	if seesEveryProject(access) {
		return hidden, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT ps.project_id FROM space_project_setups ps WHERE ps.space_id=$1 AND ps.access='picked'
		AND NOT `+pickedMemberSQL, spaceID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		hidden[id] = true
	}
	return hidden, rows.Err()
}

func projectHiddenTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, projectID string) (bool, error) {
	if seesEveryProject(access) {
		return false, nil
	}
	var hidden bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_project_setups ps WHERE ps.project_id=$1 AND ps.access='picked'
		AND NOT `+pickedMemberSQL+`)`, projectID, userID).Scan(&hidden)
	return hidden, err
}

func userSeesProjectTx(ctx context.Context, tx *sql.Tx, spaceID, userID, projectID string) (bool, error) {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if errors.Is(err, ErrSpaceForbidden) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	hidden, err := projectHiddenTx(ctx, tx, access, userID, projectID)
	return !hidden, err
}

func requireProjectVisibleTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, projectID string) error {
	hidden, err := projectHiddenTx(ctx, tx, access, userID, projectID)
	if err != nil {
		return err
	}
	if hidden {
		return ErrSpaceNotFound
	}
	return nil
}

func (db *Database) RequireTaskContentVisible(ctx context.Context, userID, spaceID, kind, id string) error {
	if id == "" {
		return nil
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if seesEveryProject(access) {
			return nil
		}
		var query string
		switch kind {
		case "project":
			query = `SELECT id FROM space_projects WHERE space_id=$1 AND id=$2`
		case "task":
			query = `SELECT project_id FROM space_tasks WHERE space_id=$1 AND id=$2`
		case "comment":
			query = `SELECT t.project_id FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.space_id=$1 AND c.id=$2`
		default:
			return ErrSpaceInvalid
		}
		var projectID string
		err = tx.QueryRowContext(ctx, query, spaceID, id).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return requireProjectVisibleTx(ctx, tx, access, userID, projectID)
	})
}

func projectMembersTx(ctx context.Context, tx *sql.Tx, projectID string) ([]string, error) {
	members := []string{}
	rows, err := tx.QueryContext(ctx, `SELECT pm.user_id FROM space_project_members pm
		JOIN space_members m ON m.space_id=pm.space_id AND m.user_id=pm.user_id AND m.joined_at<=pm.created_at
		WHERE pm.project_id=$1 ORDER BY pm.created_at,pm.user_id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		members = append(members, id)
	}
	return members, rows.Err()
}

func replaceProjectAccessTx(ctx context.Context, tx *sql.Tx, spaceID, projectID, userID, mode string, members []string, actor taskActor) error {
	mode = strings.TrimSpace(mode)
	if mode != ProjectAccessEveryone && mode != ProjectAccessPicked {
		return ErrSpaceInvalid
	}
	if len(members) > maxProjectMembers {
		return ErrSpaceInvalid
	}
	wanted := map[string]bool{userID: true}
	for _, member := range members {
		if member = strings.TrimSpace(member); member != "" {
			wanted[member] = true
		}
	}
	ids := make([]string, 0, len(wanted))
	for id := range wanted {
		ids = append(ids, id)
	}
	var known int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_members WHERE space_id=$1 AND user_id=ANY($2)`, spaceID, pq.Array(ids)).Scan(&known); err != nil {
		return err
	}
	if known != len(ids) {
		return ErrSpaceInvalid
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_project_setups SET access=$2,updated_at=now() WHERE project_id=$1`, projectID, mode); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_members WHERE project_id=$1`, projectID); err != nil {
		return err
	}
	if mode == ProjectAccessEveryone {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_members(project_id,space_id,user_id) SELECT $1,$2,unnest($3::text[])`, projectID, spaceID, pq.Array(ids)); err != nil {
		return err
	}
	return unassignOutsidersTx(ctx, tx, spaceID, projectID, actor)
}

func unassignOutsidersTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, actor taskActor) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT assignee_user_id FROM space_tasks WHERE project_id=$1 AND assignee_user_id IS NOT NULL`, projectID)
	if err != nil {
		return err
	}
	var assignees []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		assignees = append(assignees, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, assignee := range assignees {
		sees, err := userSeesProjectTx(ctx, tx, spaceID, assignee, projectID)
		if err != nil {
			return err
		}
		if sees {
			continue
		}
		taskRows, err := tx.QueryContext(ctx, `UPDATE space_tasks SET assignee_user_id=NULL,revision=revision+1,updated_at=now()
			WHERE project_id=$1 AND assignee_user_id=$2 RETURNING id`, projectID, assignee)
		if err != nil {
			return err
		}
		var taskIDs []string
		for taskRows.Next() {
			var id string
			if err := taskRows.Scan(&id); err != nil {
				taskRows.Close()
				return err
			}
			taskIDs = append(taskIDs, id)
		}
		if err := taskRows.Close(); err != nil {
			return err
		}
		raw, _ := json.Marshal(map[string]any{"user_id": "", "agent_id": ""})
		for _, taskID := range taskIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_activity(space_id,task_id,actor_user_id,actor_agent_id,actor_github,kind,data)
				VALUES($1,$2,NULLIF($3,''),$4,$5,'assignee',$6)`, spaceID, taskID, actor.userID, actor.agentID, actor.github, raw); err != nil {
				return err
			}
			task, err := spaceTaskRowForEventTx(ctx, tx, spaceID, taskID)
			if err != nil {
				return err
			}
			if err := recordTaskEventTx(ctx, tx, spaceID, actor.userID, "task.updated", task); err != nil {
				return err
			}
		}
	}
	return nil
}

func spaceTaskRowForEventTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string) (*SpaceTask, error) {
	out := &SpaceTask{}
	if err := scanSpaceTask(tx.QueryRowContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE t.space_id=$1 AND t.id=$2`, spaceID, taskID), out); err != nil {
		return nil, err
	}
	return out, nil
}

func taskEventProjectID(ctx context.Context, tx *sql.Tx, event SpaceEvent) (string, error) {
	var payload struct {
		ProjectID string `json:"project_id"`
		TaskID    string `json:"task_id"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", err
	}
	if payload.ProjectID != "" {
		return payload.ProjectID, nil
	}
	if strings.HasPrefix(event.EventType, "project.") {
		return event.EntityID, nil
	}
	if payload.TaskID == "" {
		return "", nil
	}
	var projectID string
	err := tx.QueryRowContext(ctx, `SELECT project_id FROM space_tasks WHERE id=$1`, payload.TaskID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return "gone:" + payload.TaskID, nil
	}
	return projectID, err
}

func taskEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	if strings.HasSuffix(event.EventType, ".removed") {
		return true, nil
	}
	projectID, err := taskEventProjectID(ctx, tx, event)
	if err != nil {
		return false, err
	}
	if projectID == "" {
		return true, nil
	}
	key := event.SpaceID + "\x00project\x00" + projectID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	var exists bool
	var access string
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_projects WHERE id=$1),
		COALESCE((SELECT access FROM space_project_setups WHERE project_id=$1),'everyone')`, projectID).Scan(&exists, &access); err != nil {
		return false, err
	}
	visible := exists && access != ProjectAccessPicked
	if !visible {
		manageKey := event.SpaceID + "\x00sees-every-project"
		every, known := cache[manageKey]
		if !known {
			memberAccess, err := memberAccessTx(ctx, tx, event.SpaceID, userID)
			if errors.Is(err, ErrSpaceForbidden) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			every = seesEveryProject(memberAccess)
			cache[manageKey] = every
		}
		switch {
		case every:
			visible = true
		case exists:
			if visible, err = userSeesProjectTx(ctx, tx, event.SpaceID, userID, projectID); err != nil {
				return false, err
			}
		}
	}
	cache[key] = visible
	return visible, nil
}

func taskProjectsTx(ctx context.Context, tx *sql.Tx, taskIDs []string) (map[string]string, error) {
	projects := map[string]string{}
	if len(taskIDs) == 0 {
		return projects, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,project_id FROM space_tasks WHERE id=ANY($1)`, pq.Array(taskIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, projectID string
		if err := rows.Scan(&id, &projectID); err != nil {
			return nil, err
		}
		projects[id] = projectID
	}
	return projects, rows.Err()
}

func visibleRelationsTx(ctx context.Context, tx *sql.Tx, relations []SpaceTaskRelation, hidden map[string]bool) ([]SpaceTaskRelation, error) {
	ids := make([]string, 0, len(relations))
	for _, relation := range relations {
		ids = append(ids, relation.Task.ID)
	}
	projects, err := taskProjectsTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	kept := []SpaceTaskRelation{}
	for _, relation := range relations {
		if !hidden[projects[relation.Task.ID]] {
			kept = append(kept, relation)
		}
	}
	return kept, nil
}

func hiddenList(hidden map[string]bool) []string {
	list := make([]string, 0, len(hidden))
	for id := range hidden {
		list = append(list, id)
	}
	return list
}
