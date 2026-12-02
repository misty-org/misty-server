package db

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceTaskTimeEntry struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Note      string     `json:"note"`
}

type SpaceTaskTimeInput struct {
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Note      *string    `json:"note"`
	Stop      bool       `json:"stop"`
}

func spaceTaskTimeTx(ctx context.Context, tx *sql.Tx, taskID string) ([]SpaceTaskTimeEntry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(user_id,''),started_at,ended_at,note FROM space_task_time_entries WHERE task_id=$1 ORDER BY started_at DESC,id LIMIT 500`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceTaskTimeEntry{}
	for rows.Next() {
		var entry SpaceTaskTimeEntry
		if err := rows.Scan(&entry.ID, &entry.UserID, &entry.StartedAt, &entry.EndedAt, &entry.Note); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (db *Database) LogSpaceTaskTime(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskTimeInput) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		note := ""
		if input.Note != nil {
			note = strings.TrimSpace(*input.Note)
			if utf8.RuneCountInString(note) > 500 {
				return ErrSpaceInvalid
			}
		}
		if input.Stop {
			res, err := tx.ExecContext(ctx, `UPDATE space_task_time_entries SET ended_at=greatest(now(),started_at) WHERE task_id=$1 AND user_id=$2 AND ended_at IS NULL`, taskID, userID)
			if err != nil {
				return err
			}
			if count, _ := res.RowsAffected(); count == 0 {
				return ErrSpaceNotFound
			}
			return nil
		}
		started := time.Now()
		if input.StartedAt != nil {
			started = *input.StartedAt
		}
		if input.EndedAt != nil && input.EndedAt.Before(started) {
			return ErrSpaceInvalid
		}
		if input.EndedAt == nil {
			var running bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_task_time_entries WHERE task_id=$1 AND user_id=$2 AND ended_at IS NULL)`, taskID, userID).Scan(&running); err != nil {
				return err
			}
			if running {
				return ErrSpaceConflict
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_time_entries(id,space_id,task_id,user_id,started_at,ended_at,note) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			"space_time_"+uuid.NewString(), spaceID, taskID, userID, started, input.EndedAt, note); err != nil {
			return err
		}
		if input.EndedAt != nil {
			return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "time", map[string]any{"seconds": int64(input.EndedAt.Sub(started).Seconds())})
		}
		return nil
	})
}

func (db *Database) UpdateSpaceTaskTime(ctx context.Context, userID, spaceID, taskID, entryID string, input SpaceTaskTimeInput, remove bool) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, access *memberAccess, _ taskActor, creator string) error {
		var owner string
		var started time.Time
		var ended *time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(user_id,''),started_at,ended_at FROM space_task_time_entries WHERE id=$1 AND task_id=$2 FOR UPDATE`, entryID, taskID).Scan(&owner, &started, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if owner != userID && !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if remove {
			_, err := tx.ExecContext(ctx, `DELETE FROM space_task_time_entries WHERE id=$1`, entryID)
			return err
		}
		if input.StartedAt != nil {
			started = *input.StartedAt
		}
		if input.EndedAt != nil {
			ended = input.EndedAt
		}
		if ended != nil && ended.Before(started) {
			return ErrSpaceInvalid
		}
		note := ""
		if input.Note != nil {
			note = strings.TrimSpace(*input.Note)
			if utf8.RuneCountInString(note) > 500 {
				return ErrSpaceInvalid
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_task_time_entries SET started_at=$2,ended_at=$3,note=CASE WHEN $4 THEN $5 ELSE note END WHERE id=$1`,
			entryID, started, ended, input.Note != nil, note)
		return err
	})
}

func fillRequiredFieldsTx(ctx context.Context, tx *sql.Tx, projectID string, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value)
		SELECT t.space_id,t.id,f.id,f.default_value FROM space_tasks t JOIN space_project_fields f ON f.project_id=$1
		WHERE t.id=ANY($2) AND f.required AND f.default_value<>'' ON CONFLICT (task_id,field_id) DO NOTHING`, projectID, pq.Array(taskIDs))
	return err
}
