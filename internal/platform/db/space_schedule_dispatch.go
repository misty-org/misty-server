package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Draft prompts, host IDs and workflow decisions are private to the initiator.
// Once dispatched, the resulting thread follows ordinary channel visibility.
func visibleAutomationsTx[T any](ctx context.Context, tx *sql.Tx, userID, spaceID string, rows []T, channelID func(T) string) ([]T, error) {
	visible := rows[:0]
	channels := make(map[string]bool)
	for _, row := range rows {
		id := channelID(row)
		if _, known := channels[id]; !known {
			_, err := agentChannelTx(ctx, tx, userID, spaceID, id)
			if err != nil && !errors.Is(err, ErrSpaceNotFound) && !errors.Is(err, ErrSpaceForbidden) {
				return nil, err
			}
			channels[id] = err == nil
		}
		if channels[id] {
			visible = append(visible, row)
		}
	}
	return visible, nil
}

func (db *Database) enqueueAutomationTx(ctx context.Context, tx *sql.Tx, actor, space, channel, thread, prompt, target string) error {
	return db.enqueueIdentifiedAutomationTx(ctx, tx, actor, space, channel, thread, prompt, target, "auto_"+uuid.NewString())
}

func (db *Database) enqueueIdentifiedAutomationTx(ctx context.Context, tx *sql.Tx, actor, space, channel, thread, prompt, target, nonce string) error {
	return db.enqueueWorkflowPromptTx(ctx, tx, actor, space, channel, thread, prompt, target, nonce, 0)
}

func (db *Database) enqueueWorkflowPromptTx(ctx context.Context, tx *sql.Tx, actor, space, channel, thread, prompt, target, nonce string, timeout WorkflowTimeoutMS) error {
	payload := map[string]any{"v": 1, "text": prompt}
	if timeout != 0 {
		payload["workflow_timeout_ms"] = timeout
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM space_agent_environments WHERE thread_id=$1 AND automatic),0)`, thread).Scan(&revision); err != nil {
		return err
	}
	return db.sendAgentThreadMessageTx(ctx, tx, actor, space, channel, thread, AgentSend{EnvironmentRevision: revision, Body: body, ClientNonce: nonce, Target: target, HostOnly: target != "", workflowTimeout: timeout}, nil, &AgentSent{})
}

func (db *Database) dispatchAutomationTx(ctx context.Context, tx *sql.Tx, actor, space, channel, title, prompt, target, nonce string) (string, error) {
	var thread AgentThread
	if err := db.createAgentThreadTx(ctx, tx, actor, space, channel, AgentThreadInput{Title: &title}, &thread); err != nil {
		return "", err
	}
	if err := db.enqueueIdentifiedAutomationTx(ctx, tx, actor, space, channel, thread.ID, prompt, target, nonce); err != nil {
		return "", err
	}
	return thread.ID, nil
}

// Claim, queue, and advance the clock in one transaction. A failed dispatch
// rolls back its new thread and records the attempt without leaking SQL errors.
func (db *Database) runSchedule(ctx context.Context, actor, space, id string, dueBefore time.Time, ifVersion string) (string, error) {
	var thread string
	var sendErr error
	automatic := !dueBefore.IsZero()
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var config SpaceSchedule
		var err error
		if automatic {
			config, err = readScheduleConfig(tx.QueryRowContext(ctx, scheduleConfigSelect+`WHERE enabled AND next_run_at <= $1 ORDER BY next_run_at LIMIT 1 FOR UPDATE SKIP LOCKED`, dueBefore))
		} else {
			if _, err = spaceMemberTx(ctx, tx, space, actor); err != nil {
				return err
			}
			config, err = lockUserScheduleTx(ctx, tx, actor, space, id, ifVersion)
		}
		if err != nil {
			return err
		}
		if automatic {
			next, err := NextScheduleTime(config.Schedule, time.Now().UTC())
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE space_schedules SET next_run_at=$2 WHERE id=$1`, config.ID, next); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "SAVEPOINT automation_dispatch"); err != nil {
			return err
		}
		// Existing schedules from before device selection must not silently fall
		// back to an unpinned desktop execution. The owner can edit and resume.
		attemptID := "auto_" + uuid.NewString()
		if config.Target == "" {
			sendErr = ErrSpaceInvalid
		} else {
			thread, sendErr = db.dispatchAutomationTx(ctx, tx, config.CreatedBy, config.SpaceID, config.ConversationID, config.Name, config.Prompt, config.Target, attemptID)
		}
		status, message := "ok", ""
		if sendErr != nil {
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT automation_dispatch"); err != nil {
				return err
			}
			status, message = "error", "Couldn’t queue this run. Check channel access and the selected device."
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO space_schedule_attempts(id,schedule_id,channel_id,thread_id,automatic,queued)
            VALUES($1,$2,$3,NULLIF($4,''),$5,$6)`, attemptID, config.ID, config.ConversationID, thread, automatic, sendErr == nil); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_schedules SET last_status=$2,last_error=$3,last_run_at=now(),updated_at=now() WHERE id=$1`, config.ID, status, message)
		return err
	})
	if err != nil {
		return "", err
	}
	if automatic {
		return thread, nil
	}
	return thread, sendErr
}

func (db *Database) RunSpaceScheduleNow(ctx context.Context, userID, spaceID, scheduleID string) (string, error) {
	return db.RunSpaceScheduleNowIfCurrent(ctx, userID, spaceID, scheduleID, "")
}

func (db *Database) RunSpaceScheduleNowIfCurrent(ctx context.Context, userID, spaceID, scheduleID, ifVersion string) (string, error) {
	return db.runSchedule(ctx, userID, spaceID, scheduleID, time.Time{}, ifVersion)
}

func (db *Database) ProcessDueSchedules(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 20
	}
	now := time.Now().UTC()
	for i := 0; i < limit; i++ {
		_, err := db.runSchedule(ctx, "", "", "", now, "")
		if errors.Is(err, sql.ErrNoRows) {
			return i, nil
		}
		if err != nil {
			return i, err
		}
	}
	return limit, nil
}
