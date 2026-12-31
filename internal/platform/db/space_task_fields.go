package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

type taskRow struct {
	teamID, title, description, status, priority, assigneeUser, startOn, dueOn, parent string
}

func taskRowTx(ctx context.Context, tx *sql.Tx, taskID string) (taskRow, error) {
	var row taskRow
	err := tx.QueryRowContext(ctx, `SELECT team_id,title,description,status,priority,COALESCE(assignee_user_id,''),
		COALESCE(to_char(start_on,'YYYY-MM-DD'),''),COALESCE(to_char(due_on,'YYYY-MM-DD'),''),COALESCE(parent_task_id,'') FROM space_tasks WHERE id=$1`, taskID).Scan(
		&row.teamID, &row.title, &row.description, &row.status, &row.priority, &row.assigneeUser, &row.startOn, &row.dueOn, &row.parent)
	return row, err
}

func applySpaceTaskInputTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actorID string, input SpaceTaskInput, record bool) error {
	before, err := taskRowTx(ctx, tx, taskID)
	if err != nil {
		return err
	}
	note := func(kind string, data map[string]any) error {
		if !record {
			return nil
		}
		if input.byRule {
			if data == nil {
				data = map[string]any{}
			}
			data["by_rule"] = true
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, kind, data)
	}
	set := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_tasks SET `+query+` WHERE id=$1`, append([]any{taskID}, args...)...)
		return err
	}
	if input.Title != nil {
		title, err := normalizeTaskTitle(*input.Title)
		if err != nil {
			return err
		}
		if title != before.title {
			if err := set(`title=$2`, title); err != nil {
				return err
			}
			if err := note("title", map[string]any{"from": before.title, "to": title}); err != nil {
				return err
			}
		}
	}
	if input.Description != nil {
		description := strings.TrimRight(*input.Description, " \n\t")
		if utf8.RuneCountInString(description) > 20000 {
			return ErrSpaceInvalid
		}
		if description != before.description {
			if err := set(`description=$2`, description); err != nil {
				return err
			}
			if err := noteDescriptionTx(ctx, tx, taskID, actorID, before.description, note); err != nil {
				return err
			}
			if err := tellNewlyNamedTx(ctx, tx, spaceID, taskID, actorID, before.description, description); err != nil {
				return err
			}
		}
	}
	if input.Priority != nil && *input.Priority != before.priority {
		if !taskPriorities[*input.Priority] {
			return ErrSpaceInvalid
		}
		if err := set(`priority=$2`, *input.Priority); err != nil {
			return err
		}
		if err := note("priority", map[string]any{"from": before.priority, "to": *input.Priority}); err != nil {
			return err
		}
	}
	priority := before.priority
	if input.Priority != nil {
		priority = *input.Priority
	}
	status := before.status
	if input.ColumnID != nil {
		column := strings.TrimSpace(*input.ColumnID)
		kind, name, err := taskColumnTx(ctx, tx, before.teamID, column)
		if err != nil {
			return err
		}
		if kind != "" && input.Status != nil && *input.Status != kind {
			return ErrSpaceInvalid
		}
		if kind != "" && input.Status == nil {
			input.Status = &kind
		}
		if err := set(`column_id=NULLIF($2,'')`, column); err != nil {
			return err
		}
		if name != "" && (kind == before.status) {
			if err := note("column", map[string]any{"to": name}); err != nil {
				return err
			}
		}
	}
	if input.Status != nil && *input.Status != before.status {
		if !taskStatuses[*input.Status] {
			return ErrSpaceInvalid
		}
		status = *input.Status
		if status == "triage" {
			if triage, _, err := teamHabitsTx(ctx, tx, before.teamID); err != nil || !triage {
				return cmp.Or(err, ErrSpaceInvalid)
			}
		}
		if before.status == "triage" && priority == "none" && !taskClosed(status) {
			if err := requireNoTriagePriorityTx(ctx, tx, before.teamID); err != nil {
				return err
			}
		}
		if err := set(`status=$2,completed_at=CASE WHEN $3 THEN COALESCE(completed_at,now()) END`, status, taskClosed(status)); err != nil {
			return err
		}
		if input.ColumnID == nil {
			if err := set(`column_id=(SELECT id FROM space_team_columns WHERE team_id=$2 AND kind=$3 ORDER BY position,id LIMIT 1)`, before.teamID, status); err != nil {
				return err
			}
		}
		if err := note("status", map[string]any{"from": before.status, "to": status}); err != nil {
			return err
		}
		if record {
			if err := tellSubscribersTx(ctx, tx, spaceID, taskID, actorID, "status", map[string]any{"from": before.status, "to": status}, nil); err != nil {
				return err
			}
		}
		if status == "done" {
			if err := repeatTaskTx(ctx, tx, spaceID, taskID, actorID); err != nil {
				return err
			}
		}
	}
	if input.After != nil || (input.Status != nil && status != before.status) {
		var rank string
		if input.After != nil {
			rank, err = taskRankAfterTx(ctx, tx, before.teamID, status, *input.After, taskID)
		} else {
			rank, err = taskRankLastTx(ctx, tx, before.teamID, status)
		}
		if err != nil {
			return err
		}
		if err := set(`rank=$2`, rank); err != nil {
			return err
		}
	}
	if err := applyTaskAssigneeTx(ctx, tx, spaceID, taskID, actorID, input, before, set, note); err != nil {
		return err
	}
	start, due := before.startOn, before.dueOn
	if input.StartOn != nil {
		start = *input.StartOn
	}
	if input.DueOn != nil {
		due = *input.DueOn
	}
	for _, day := range []string{start, due} {
		if day != "" {
			if _, err := time.Parse("2006-01-02", day); err != nil {
				return ErrSpaceInvalid
			}
		}
	}
	if start != "" && due != "" && start > due {
		return ErrSpaceInvalid
	}
	if start != before.startOn || due != before.dueOn {
		if err := set(`start_on=NULLIF($2,'')::date,due_on=NULLIF($3,'')::date`, start, due); err != nil {
			return err
		}
	}
	if start != before.startOn {
		if err := note("start", map[string]any{"from": before.startOn, "to": start}); err != nil {
			return err
		}
	}
	if due != before.dueOn {
		if err := note("due", map[string]any{"from": before.dueOn, "to": due}); err != nil {
			return err
		}
	}
	if input.ParentTaskID != nil && *input.ParentTaskID != before.parent {
		if err := applyTaskParentTx(ctx, tx, taskID, before.teamID, *input.ParentTaskID, set); err != nil {
			return err
		}
		if err := note("parent", map[string]any{"to": *input.ParentTaskID}); err != nil {
			return err
		}
	}
	if err := applyTaskPlaceTx(ctx, tx, taskID, before.teamID, actorID, input, set, note); err != nil {
		return err
	}
	if input.CycleID == nil && status != before.status {
		if err := joinCycleTx(ctx, tx, taskID, before.teamID, note); err != nil {
			return err
		}
	}
	if input.Recurrence != nil {
		if err := applyTaskRecurrenceTx(ctx, tx, taskID, input.Recurrence, note); err != nil {
			return err
		}
	}
	if input.Fields != nil {
		if err := applyTaskFieldValuesTx(ctx, tx, spaceID, taskID, before.teamID, *input.Fields, note); err != nil {
			return err
		}
	}
	if input.LabelIDs != nil {
		if err := applyTaskLabelsTx(ctx, tx, spaceID, taskID, *input.LabelIDs, note); err != nil {
			return err
		}
	}
	if record && status != before.status && taskClosed(status) {
		if err := finishFamilyTx(ctx, tx, spaceID, taskID, before.teamID, before.parent, actorID, status); err != nil {
			return err
		}
	}
	if input.Archived != nil {
		if err := set(`archived_at=CASE WHEN $2 THEN COALESCE(archived_at,now()) END`, *input.Archived); err != nil {
			return err
		}
		kind := "restored"
		if *input.Archived {
			kind = "archived"
		}
		if err := note(kind, nil); err != nil {
			return err
		}
	}
	if record && (taskClosed(status) != taskClosed(before.status) || input.Archived != nil) {
		return tellBlockedTx(ctx, tx, spaceID, taskID, actorID)
	}
	return nil
}

func applyTaskAssigneeTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID string, input SpaceTaskInput, before taskRow,
	set func(string, ...any) error, note func(string, map[string]any) error) error {
	if input.AssigneeUserID == nil {
		return nil
	}
	user := strings.TrimSpace(*input.AssigneeUserID)
	if user == before.assigneeUser {
		return nil
	}
	if user != "" {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, user); err != nil {
			return ErrSpaceInvalid
		}
		sees, err := userSeesTeamTx(ctx, tx, user, before.teamID)
		if err != nil {
			return err
		}
		if !sees {
			return ErrSpaceInvalid
		}
	}
	if err := set(`assignee_user_id=NULLIF($2,'')`, user); err != nil {
		return err
	}
	if user != "" {
		if err := subscribeTx(ctx, tx, spaceID, taskID, user); err != nil {
			return err
		}
		if err := tellTaskInboxTx(ctx, tx, spaceID, taskID, actorID, "assigned", nil, []string{user}); err != nil {
			return err
		}
	}
	if user != "" && user != actorID {
		if err := addTaskNewsTx(ctx, tx, []taskNews{{user, taskID, spaceID, "assigned", ""}}); err != nil {
			return err
		}
	}
	return note("assignee", map[string]any{"user_id": user})
}

func applyTaskParentTx(ctx context.Context, tx *sql.Tx, taskID, teamID, parentID string, set func(string, ...any) error) error {
	if parentID == "" {
		return set(`parent_task_id=NULL`)
	}
	if parentID == taskID {
		return ErrSpaceInvalid
	}
	var parentTeam string
	err := tx.QueryRowContext(ctx, `SELECT team_id FROM space_tasks WHERE id=$1`, parentID).Scan(&parentTeam)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && parentTeam != teamID) {
		return ErrSpaceInvalid
	}
	if err != nil {
		return err
	}
	var above, below int
	var loops bool
	if err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id,depth) AS (
			SELECT $1::text,1 UNION ALL SELECT t.parent_task_id,u.depth+1 FROM space_tasks t JOIN up u ON t.id=u.id
			WHERE t.parent_task_id IS NOT NULL AND u.depth<64)
		SELECT max(depth),bool_or(id=$2) FROM up`, parentID, taskID).Scan(&above, &loops); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `WITH RECURSIVE down(id,depth) AS (
			SELECT $1::text,0 UNION ALL SELECT t.id,d.depth+1 FROM space_tasks t JOIN down d ON t.parent_task_id=d.id WHERE d.depth<64)
		SELECT max(depth) FROM down`, taskID).Scan(&below); err != nil {
		return err
	}
	if loops || above+below > maxTaskDepth {
		return ErrSpaceInvalid
	}
	return set(`parent_task_id=$2`, parentID)
}

const maxTaskLabels = 20
const maxTaskDepth = 6

func applyTaskLabelsTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, labelIDs []string, note func(string, map[string]any) error) error {
	seen := map[string]bool{}
	labels := []string{}
	for _, id := range labelIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			labels = append(labels, id)
		}
	}
	if len(labels) > maxTaskLabels {
		return ErrSpaceInvalid
	}
	var known int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_labels WHERE space_id=$1 AND id=ANY($2)`, spaceID, pq.Array(labels)).Scan(&known); err != nil {
		return err
	}
	if known != len(labels) {
		return ErrSpaceInvalid
	}
	labels, err := onePerGroupTx(ctx, tx, labels)
	if err != nil {
		return err
	}
	var current []string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(array_agg(label_id ORDER BY label_id),'{}') FROM space_task_label_links WHERE task_id=$1`, taskID).Scan(pq.Array(&current)); err != nil {
		return err
	}
	if sameStringSet(current, labels) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_label_links WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id) SELECT $1,$2,unnest($3::text[])`,
		spaceID, taskID, pq.Array(labels)); err != nil {
		return err
	}
	return note("labels", map[string]any{"to": labels})
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	in := map[string]bool{}
	for _, v := range a {
		in[v] = true
	}
	for _, v := range b {
		if !in[v] {
			return false
		}
	}
	return true
}
