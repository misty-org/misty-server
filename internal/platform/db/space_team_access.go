package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lib/pq"
)

func hiddenTeamsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) (map[string]bool, error) {
	ids, err := idsTx(ctx, tx, `SELECT team.id FROM space_teams team WHERE team.space_id=$1 AND NOT misty_sees_team(team.id,$2)`, spaceID, userID)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, id := range ids {
		hidden[id] = true
	}
	return hidden, nil
}

// userSeesTeamTx holds for an open team of someone's Space, and for a private one they are in.
func userSeesTeamTx(ctx context.Context, tx *sql.Tx, userID, teamID string) (bool, error) {
	return seesTx(ctx, tx, "misty_sees_team", teamID, userID)
}

func requireTeamVisibleTx(ctx context.Context, tx *sql.Tx, userID, teamID string) error {
	sees, err := userSeesTeamTx(ctx, tx, userID, teamID)
	if err != nil {
		return err
	}
	if !sees {
		return ErrSpaceNotFound
	}
	return nil
}

func requireTeamContentMemberTx(ctx context.Context, tx *sql.Tx, userID, spaceID, kind, id string) error {
	if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	var query string
	switch kind {
	case "task":
		query = `SELECT team_id FROM space_tasks WHERE space_id=$1 AND id=$2`
	case "comment":
		query = `SELECT t.team_id FROM comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.space_id=$1 AND c.id=$2`
	default:
		return ErrSpaceInvalid
	}
	var teamID string
	err := tx.QueryRowContext(ctx, query, spaceID, id).Scan(&teamID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSpaceNotFound
	}
	if err != nil {
		return err
	}
	return requireTeamVisibleTx(ctx, tx, userID, teamID)
}

func (db *Database) RequireTaskContentVisible(ctx context.Context, userID, spaceID, kind, id string) error {
	if id == "" {
		return nil
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if kind == "project" {
			return requireProjectVisibleTx(ctx, tx, userID, spaceID, id)
		}
		var query string
		switch kind {
		case "team":
			query = `SELECT id FROM space_teams WHERE space_id=$1 AND id=$2`
		case "task":
			query = `SELECT team_id FROM space_tasks WHERE space_id=$1 AND id=$2`
		case "comment":
			query = `SELECT t.team_id FROM comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.space_id=$1 AND c.id=$2`
		default:
			return ErrSpaceInvalid
		}
		var teamID string
		err := tx.QueryRowContext(ctx, query, spaceID, id).Scan(&teamID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return requireTeamVisibleTx(ctx, tx, userID, teamID)
	})
}

func unassignOutsidersTx(ctx context.Context, tx *sql.Tx, spaceID, teamID string, actorID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT assignee_user_id FROM space_tasks WHERE team_id=$1 AND assignee_user_id IS NOT NULL`, teamID)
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
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, assignee := range assignees {
		sees, err := userSeesTeamTx(ctx, tx, assignee, teamID)
		if err != nil {
			return err
		}
		if sees {
			continue
		}
		taskRows, err := tx.QueryContext(ctx, `UPDATE space_tasks SET assignee_user_id=NULL,revision=revision+1,updated_at=now()
			WHERE team_id=$1 AND assignee_user_id=$2 RETURNING id`, teamID, assignee)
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
		if err := cmp.Or(taskRows.Err(), taskRows.Close()); err != nil {
			return err
		}
		raw, _ := json.Marshal(map[string]any{"user_id": ""})
		for _, taskID := range taskIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO history(about,space_id,task_id,actor_user_id,kind,data)
				VALUES('task',$1,$2,NULLIF($3,''),'assignee',$4)`, spaceID, taskID, actorID, raw); err != nil {
				return err
			}
			task, err := spaceTaskRowForEventTx(ctx, tx, spaceID, taskID)
			if err != nil {
				return err
			}
			if err := recordTaskEventTx(ctx, tx, spaceID, actorID, "task.updated", task); err != nil {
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

func taskEventTeamID(ctx context.Context, tx *sql.Tx, event SpaceEvent) (string, error) {
	var payload struct {
		TeamID string `json:"team_id"`
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return "", err
	}
	if payload.TeamID != "" {
		return payload.TeamID, nil
	}
	if strings.HasPrefix(event.EventType, "team.") {
		return event.EntityID, nil
	}
	if payload.TaskID == "" {
		return "", nil
	}
	answers := sharedAnswersIn(ctx)
	if answers != nil {
		if teamID, ok := answers.teams[payload.TaskID]; ok {
			return teamID, nil
		}
	}
	var teamID string
	err := tx.QueryRowContext(ctx, `SELECT team_id FROM space_tasks WHERE id=$1`, payload.TaskID).Scan(&teamID)
	if errors.Is(err, sql.ErrNoRows) {
		teamID, err = "gone:"+payload.TaskID, nil
	}
	if err == nil && answers != nil {
		if answers.teams == nil {
			answers.teams = map[string]string{}
		}
		answers.teams[payload.TaskID] = teamID
	}
	return teamID, err
}

func taskEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	if strings.HasSuffix(event.EventType, ".removed") {
		return true, nil
	}
	teamID, err := taskEventTeamID(ctx, tx, event)
	if err != nil {
		return false, err
	}
	if teamID == "" {
		return true, nil
	}
	key := event.SpaceID + "\x00team\x00" + teamID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	visible, err := userSeesTeamTx(ctx, tx, userID, teamID)
	if err != nil {
		return false, err
	}
	cache[key] = visible
	return visible, nil
}

func taskTeamsTx(ctx context.Context, tx *sql.Tx, taskIDs []string) (map[string]string, error) {
	teams := map[string]string{}
	if len(taskIDs) == 0 {
		return teams, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,team_id FROM space_tasks WHERE id=ANY($1)`, pq.Array(taskIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, teamID string
		if err := rows.Scan(&id, &teamID); err != nil {
			return nil, err
		}
		teams[id] = teamID
	}
	return teams, rows.Err()
}

func visibleRelationsTx(ctx context.Context, tx *sql.Tx, relations []SpaceTaskRelation, hidden map[string]bool) ([]SpaceTaskRelation, error) {
	ids := make([]string, 0, len(relations))
	for _, relation := range relations {
		ids = append(ids, relation.Task.ID)
	}
	teams, err := taskTeamsTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	kept := []SpaceTaskRelation{}
	for _, relation := range relations {
		if !hidden[teams[relation.Task.ID]] {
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
