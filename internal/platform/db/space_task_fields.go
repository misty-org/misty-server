package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

type taskRow struct {
	projectID, title, description, status, priority, assigneeUser, assigneeAgent, dueOn, parent string
}

func taskRowTx(ctx context.Context, tx *sql.Tx, taskID string) (taskRow, error) {
	var row taskRow
	err := tx.QueryRowContext(ctx, `SELECT project_id,title,description,status,priority,COALESCE(assignee_user_id,''),assignee_agent_id,
		COALESCE(to_char(due_on,'YYYY-MM-DD'),''),COALESCE(parent_task_id,'') FROM space_tasks WHERE id=$1`, taskID).Scan(
		&row.projectID, &row.title, &row.description, &row.status, &row.priority, &row.assigneeUser, &row.assigneeAgent, &row.dueOn, &row.parent)
	return row, err
}

func applySpaceTaskInputTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actor taskActor, input SpaceTaskInput, record bool) error {
	before, err := taskRowTx(ctx, tx, taskID)
	if err != nil {
		return err
	}
	note := func(kind string, data map[string]any) error {
		if !record {
			return nil
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, kind, data)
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
			if err := note("description", nil); err != nil {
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
	status := before.status
	if input.Status != nil && *input.Status != before.status {
		if !taskStatuses[*input.Status] {
			return ErrSpaceInvalid
		}
		status = *input.Status
		if err := set(`status=$2,completed_at=CASE WHEN $3 THEN COALESCE(completed_at,now()) END`, status, taskClosed(status)); err != nil {
			return err
		}
		if err := note("status", map[string]any{"from": before.status, "to": status}); err != nil {
			return err
		}
	}
	if input.After != nil || (input.Status != nil && status != before.status) {
		var rank string
		if input.After != nil {
			rank, err = taskRankAfterTx(ctx, tx, before.projectID, status, *input.After, taskID)
		} else {
			rank, err = taskRankLastTx(ctx, tx, before.projectID, status)
		}
		if err != nil {
			return err
		}
		if err := set(`rank=$2`, rank); err != nil {
			return err
		}
	}
	if err := applyTaskAssigneeTx(ctx, tx, spaceID, actor, input, before, set, note); err != nil {
		return err
	}
	if input.AgentThreadID != nil {
		thread := strings.TrimSpace(*input.AgentThreadID)
		if len(thread) > 200 {
			return ErrSpaceInvalid
		}
		if err := set(`agent_thread_id=$2`, thread); err != nil {
			return err
		}
	}
	if input.DueOn != nil && *input.DueOn != before.dueOn {
		var due any
		if *input.DueOn != "" {
			if _, err := time.Parse("2006-01-02", *input.DueOn); err != nil {
				return ErrSpaceInvalid
			}
			due = *input.DueOn
		}
		if err := set(`due_on=$2::date`, due); err != nil {
			return err
		}
		if err := note("due", map[string]any{"to": *input.DueOn}); err != nil {
			return err
		}
	}
	if input.ParentTaskID != nil && *input.ParentTaskID != before.parent {
		if err := applyTaskParentTx(ctx, tx, taskID, before.projectID, *input.ParentTaskID, set); err != nil {
			return err
		}
		if err := note("parent", map[string]any{"to": *input.ParentTaskID}); err != nil {
			return err
		}
	}
	if input.LabelIDs != nil {
		if err := applyTaskLabelsTx(ctx, tx, spaceID, taskID, *input.LabelIDs, note); err != nil {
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
	return nil
}

func applyTaskAssigneeTx(ctx context.Context, tx *sql.Tx, spaceID string, actor taskActor, input SpaceTaskInput, before taskRow,
	set func(string, ...any) error, note func(string, map[string]any) error) error {
	if input.AssigneeUserID == nil && input.AssigneeAgentID == nil {
		return nil
	}
	user, agent := "", ""
	if input.AssigneeUserID != nil {
		user = strings.TrimSpace(*input.AssigneeUserID)
	}
	if input.AssigneeAgentID != nil {
		agent = strings.TrimSpace(*input.AssigneeAgentID)
	}
	if user != "" && agent != "" {
		return ErrSpaceInvalid
	}
	if user == before.assigneeUser && agent == before.assigneeAgent {
		return nil
	}
	if user != "" {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, user); err != nil {
			return ErrSpaceInvalid
		}
	}
	if agent != "" {
		visible, err := agentVisibleTx(ctx, tx, actor.userID, spaceID, agent)
		if err != nil {
			return err
		}
		if !visible {
			return ErrSpaceInvalid
		}
	}
	if err := set(`assignee_user_id=NULLIF($2,''),assignee_agent_id=$3`, user, agent); err != nil {
		return err
	}
	return note("assignee", map[string]any{"user_id": user, "agent_id": agent})
}

func applyTaskParentTx(ctx context.Context, tx *sql.Tx, taskID, projectID, parentID string, set func(string, ...any) error) error {
	if parentID == "" {
		return set(`parent_task_id=NULL`)
	}
	if parentID == taskID {
		return ErrSpaceInvalid
	}
	var parentProject, grandparent string
	err := tx.QueryRowContext(ctx, `SELECT project_id,COALESCE(parent_task_id,'') FROM space_tasks WHERE id=$1`, parentID).Scan(&parentProject, &grandparent)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (parentProject != projectID || grandparent != "")) {
		return ErrSpaceInvalid
	}
	if err != nil {
		return err
	}
	var hasChildren bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_tasks WHERE parent_task_id=$1)`, taskID).Scan(&hasChildren); err != nil {
		return err
	}
	if hasChildren {
		return ErrSpaceInvalid
	}
	return set(`parent_task_id=$2`, parentID)
}

const maxTaskLabels = 20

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
