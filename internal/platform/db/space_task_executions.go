package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
)

var (
	ErrTaskExecutionForbidden = errors.New("task execution owned by another user")
	ErrTaskExecutionInvalid   = errors.New("invalid task execution payload")
	ErrTaskExecutionNotFound  = errors.New("task execution not found")

	unixPathPattern = regexp.MustCompile(`(?:/Users/|/home/|/var/|/tmp/|/private/)[^\s,;)]+`)
	winPathPattern  = regexp.MustCompile(`[A-Za-z]:\\[^\s,;)]+`)
)

const MaxTaskProgressSummaryRunes = 280

var validTaskExecutionStatuses = map[string]bool{
	"queued": true, "claimed": true, "session_bound": true, "invoked": true,
	"running": true, "needs_you": true, "pending_review": true,
	"completed": true, "failed": true, "canceled": true,
}

type SpaceTaskExecution struct {
	ID               string    `json:"id"`
	SpaceID          string    `json:"space_id"`
	TaskID           string    `json:"task_id"`
	OwnerUserID      string    `json:"owner_user_id"`
	AgentID          string    `json:"agent_id"`
	AgentDisplayName string    `json:"agent_display_name"`
	Status           string    `json:"status"`
	ProgressSummary  string    `json:"progress_summary"`
	CompletionPolicy string    `json:"completion_policy"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type UpsertTaskExecutionInput struct {
	ID               string
	AgentID          string
	AgentDisplayName string
	Status           string
	ProgressSummary  string
	CompletionPolicy string
}

// SanitizeTaskProgressSummary strips private local filesystem paths and caps length
// so shared Space teammates never see local paths, terminal dumps, or private context.
func SanitizeTaskProgressSummary(raw string) string {
	clean := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r", " "), "\n", " "))
	clean = unixPathPattern.ReplaceAllString(clean, "[local-path]")
	clean = winPathPattern.ReplaceAllString(clean, "[local-path]")
	runes := []rune(clean)
	if len(runes) > MaxTaskProgressSummaryRunes {
		return strings.TrimSpace(string(runes[:MaxTaskProgressSummaryRunes]))
	}
	return clean
}

func (db *Database) ListTaskExecutions(ctx context.Context, spaceID, taskID string) ([]SpaceTaskExecution, error) {
	var out []SpaceTaskExecution
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, space_id, task_id, owner_user_id, agent_id, agent_display_name,
			       status, progress_summary, completion_policy, created_at, updated_at
			FROM space_task_executions
			WHERE space_id = $1 AND task_id = $2
			ORDER BY updated_at DESC
			LIMIT 50
		`, spaceID, taskID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskExecution
			if err := rows.Scan(
				&item.ID, &item.SpaceID, &item.TaskID, &item.OwnerUserID,
				&item.AgentID, &item.AgentDisplayName, &item.Status,
				&item.ProgressSummary, &item.CompletionPolicy,
				&item.CreatedAt, &item.UpdatedAt,
			); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	if out == nil {
		out = []SpaceTaskExecution{}
	}
	return out, err
}

func (db *Database) CreateTaskExecution(
	ctx context.Context,
	spaceID, taskID, ownerUserID string,
	in UpsertTaskExecutionInput,
) (*SpaceTaskExecution, error) {
	id := strings.TrimSpace(in.ID)
	name := strings.TrimSpace(in.AgentDisplayName)
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "queued"
	}
	policy := strings.TrimSpace(in.CompletionPolicy)
	if policy == "" {
		policy = "human_review"
	}
	if id == "" || len(id) > 128 || name == "" || len(name) > 120 ||
		!validTaskExecutionStatuses[status] ||
		(policy != "human_review" && policy != "auto_complete") {
		return nil, ErrTaskExecutionInvalid
	}
	summary := SanitizeTaskProgressSummary(in.ProgressSummary)

	var out SpaceTaskExecution
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			INSERT INTO space_task_executions (
				id, space_id, task_id, owner_user_id, agent_id, agent_display_name,
				status, progress_summary, completion_policy
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING id, space_id, task_id, owner_user_id, agent_id, agent_display_name,
			          status, progress_summary, completion_policy, created_at, updated_at
		`, id, spaceID, taskID, ownerUserID, strings.TrimSpace(in.AgentID), name, status, summary, policy).Scan(
			&out.ID, &out.SpaceID, &out.TaskID, &out.OwnerUserID,
			&out.AgentID, &out.AgentDisplayName, &out.Status,
			&out.ProgressSummary, &out.CompletionPolicy,
			&out.CreatedAt, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) UpdateTaskExecution(
	ctx context.Context,
	spaceID, taskID, executionID, ownerUserID, status, progressSummary string,
) (*SpaceTaskExecution, error) {
	status = strings.TrimSpace(status)
	if !validTaskExecutionStatuses[status] {
		return nil, ErrTaskExecutionInvalid
	}
	summary := SanitizeTaskProgressSummary(progressSummary)

	var out SpaceTaskExecution
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var existingOwner string
		err := tx.QueryRowContext(ctx, `
			SELECT owner_user_id FROM space_task_executions
			WHERE id = $1 AND space_id = $2 AND task_id = $3
		`, executionID, spaceID, taskID).Scan(&existingOwner)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTaskExecutionNotFound
		}
		if err != nil {
			return err
		}
		if existingOwner != ownerUserID {
			return ErrTaskExecutionForbidden
		}
		return tx.QueryRowContext(ctx, `
			UPDATE space_task_executions
			SET status = $4, progress_summary = $5, updated_at = now()
			WHERE id = $1 AND space_id = $2 AND task_id = $3 AND owner_user_id = $6
			RETURNING id, space_id, task_id, owner_user_id, agent_id, agent_display_name,
			          status, progress_summary, completion_policy, created_at, updated_at
		`, executionID, spaceID, taskID, status, summary, ownerUserID).Scan(
			&out.ID, &out.SpaceID, &out.TaskID, &out.OwnerUserID,
			&out.AgentID, &out.AgentDisplayName, &out.Status,
			&out.ProgressSummary, &out.CompletionPolicy,
			&out.CreatedAt, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
