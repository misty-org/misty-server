package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const MaxBatchImportTasks = 500

type SpaceTaskBatchImportInput struct {
	ImportBatchID string           `json:"import_batch_id"`
	TeamID        string           `json:"team_id"`
	Source        string           `json:"source"`
	Tasks         []SpaceTaskInput `json:"tasks"`
}

type SpaceTaskBatchImportResult struct {
	BatchID       string      `json:"batch_id"`
	ImportedCount int         `json:"imported_count"`
	SkippedCount  int         `json:"skipped_count"`
	AlreadyRan    bool        `json:"already_ran"`
	Tasks         []SpaceTask `json:"tasks"`
}

type SpaceImportUndoResult struct {
	BatchID      string `json:"batch_id"`
	RemovedCount int    `json:"removed_count"`
}

func validImportBatchID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 128 {
		return "", ErrSpaceInvalid
	}
	for _, ch := range id {
		if ch < 0x21 || ch > 0x7e {
			return "", ErrSpaceInvalid
		}
	}
	return id, nil
}

// BatchImportSpaceTasks creates up to MaxBatchImportTasks tasks atomically for a team inside a Space,
// enforcing Space membership, team visibility, task room limits, and idempotency by import_batch_id.
func (db *Database) BatchImportSpaceTasks(ctx context.Context, userID, spaceID string, input SpaceTaskBatchImportInput) (*SpaceTaskBatchImportResult, error) {
	batchID, err := validImportBatchID(input.ImportBatchID)
	if err != nil {
		return nil, err
	}
	teamID := strings.TrimSpace(input.TeamID)
	if teamID == "" || len(input.Tasks) == 0 || len(input.Tasks) > MaxBatchImportTasks {
		return nil, ErrSpaceInvalid
	}
	source := strings.TrimSpace(input.Source)
	if len(source) > 64 {
		source = source[:64]
	}

	var result SpaceTaskBatchImportResult
	result.BatchID = batchID

	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireTeamVisibleTx(ctx, tx, userID, teamID); err != nil {
			return err
		}

		// Idempotency check for an existing batch with the same import_batch_id.
		var existingRaw []byte
		var existingKind string
		var undoneAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT kind, created_ids, undone_at FROM space_import_batches WHERE space_id=$1 AND batch_id=$2 FOR UPDATE`,
			spaceID, batchID).Scan(&existingKind, &existingRaw, &undoneAt)
		if err == nil {
			if existingKind != "tasks" {
				return ErrSpaceConflict
			}
			var existingIDs []string
			_ = json.Unmarshal(existingRaw, &existingIDs)
			result.AlreadyRan = true
			result.ImportedCount = len(existingIDs)
			result.Tasks = make([]SpaceTask, 0, len(existingIDs))
			for _, id := range existingIDs {
				if task, err := spaceTaskTx(ctx, tx, access, userID, spaceID, id); err == nil && task != nil {
					result.Tasks = append(result.Tasks, *task)
				}
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if err := requireSpaceTaskRoomTx(ctx, tx, spaceID); err != nil {
			return err
		}

		createdIDs := make([]string, 0, len(input.Tasks))
		createdTasks := make([]SpaceTask, 0, len(input.Tasks))
		skipped := 0

		for _, rawTask := range input.Tasks {
			if rawTask.Title == nil {
				skipped++
				continue
			}
			title, err := normalizeTaskTitle(*rawTask.Title)
			if err != nil {
				skipped++
				continue
			}
			status := "todo"
			if rawTask.Status != nil && taskStatuses[*rawTask.Status] {
				status = *rawTask.Status
			}
			if status, err = landingStatusTx(ctx, tx, teamID, userID, status); err != nil {
				return err
			}
			if status == "triage" {
				rawTask.ColumnID = nil
			}
			var number int64
			err = tx.QueryRowContext(ctx, `UPDATE space_teams SET next_number=next_number+1 WHERE space_id=$1 AND id=$2 AND archived_at IS NULL
				RETURNING next_number-1`, spaceID, teamID).Scan(&number)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			if err != nil {
				return err
			}
			rank, err := taskRankLastTx(ctx, tx, teamID, status)
			if err != nil {
				return err
			}
			id := "space_task_" + uuid.NewString()
			var completed *time.Time
			if taskClosed(status) {
				now := time.Now()
				completed = &now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,team_id,number,title,status,rank,created_by_user_id,completed_at)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, spaceID, teamID, number, title, status, rank, userID, completed); err != nil {
				return err
			}
			if err := subscribeTx(ctx, tx, spaceID, id, userID); err != nil {
				return err
			}
			patch := rawTask
			patch.Title, patch.Status, patch.TeamID = nil, nil, nil
			if err := applySpaceTaskInputTx(ctx, tx, spaceID, id, userID, patch, false); err != nil {
				return err
			}
			if err := fillRequiredFieldsTx(ctx, tx, teamID, []string{id}); err != nil {
				return err
			}
			if err := recordTaskActivityTx(ctx, tx, spaceID, id, userID, "created", map[string]any{
				"import_batch_id": batchID,
				"import_source":   source,
			}); err != nil {
				return err
			}
			created, err := spaceTaskTx(ctx, tx, access, userID, spaceID, id)
			if err != nil {
				return err
			}
			if err := recordTaskEventTx(ctx, tx, spaceID, userID, "task.created", created); err != nil {
				return err
			}
			createdIDs = append(createdIDs, id)
			createdTasks = append(createdTasks, *created)
		}

		idsJSON, err := json.Marshal(createdIDs)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_import_batches(batch_id,space_id,user_id,kind,source,created_ids)
			VALUES($1,$2,$3,'tasks',$4,$5)`, batchID, spaceID, userID, source, idsJSON); err != nil {
			return err
		}

		result.ImportedCount = len(createdIDs)
		result.SkippedCount = skipped
		result.Tasks = createdTasks
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// UndoSpaceTaskImportBatch deletes every task created by an earlier batch import, enforcing
// Space membership and either batch ownership or Space task management permissions.
func (db *Database) UndoSpaceTaskImportBatch(ctx context.Context, userID, spaceID, rawBatchID string) (*SpaceImportUndoResult, error) {
	batchID, err := validImportBatchID(rawBatchID)
	if err != nil {
		return nil, err
	}
	var removed int
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creatorID, kind string
		var createdRaw []byte
		var undoneAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT user_id, kind, created_ids, undone_at
			FROM space_import_batches WHERE space_id=$1 AND batch_id=$2 FOR UPDATE`,
			spaceID, batchID).Scan(&creatorID, &kind, &createdRaw, &undoneAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if kind != "tasks" {
			return ErrSpaceNotFound
		}
		if !canManageTaskContent(access, creatorID, userID) {
			return ErrSpaceForbidden
		}
		if undoneAt.Valid {
			return nil
		}
		var createdIDs []string
		if err := json.Unmarshal(createdRaw, &createdIDs); err != nil {
			return err
		}
		for _, taskID := range createdIDs {
			var teamID string
			err := tx.QueryRowContext(ctx, `DELETE FROM space_tasks WHERE space_id=$1 AND id=$2 RETURNING team_id`,
				spaceID, taskID).Scan(&teamID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			removed++
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "task.removed", taskID, map[string]any{
				"task_id": taskID, "team_id": teamID,
			}); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_import_batches SET undone_at=now() WHERE space_id=$1 AND batch_id=$2`,
			spaceID, batchID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &SpaceImportUndoResult{BatchID: batchID, RemovedCount: removed}, nil
}
