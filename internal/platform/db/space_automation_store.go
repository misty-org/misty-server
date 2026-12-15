package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

func (db *Database) ListSpaceSchedules(ctx context.Context, userID, spaceID string) ([]SpaceSchedule, error) {
	out := []SpaceSchedule{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,conversation_id,name,prompt,schedule_expr,enabled,
			next_run_at,last_run_at,last_status,last_error,created_by,created_at,updated_at,target_device_id
			FROM space_schedules WHERE space_id=$1 AND created_by=$2 ORDER BY created_at DESC`, spaceID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s SpaceSchedule
			var nextRun, lastRun sql.NullTime
			if err := rows.Scan(&s.ID, &s.SpaceID, &s.ConversationID, &s.Name, &s.Prompt, &s.Schedule, &s.Enabled,
				&nextRun, &lastRun, &s.LastStatus, &s.LastError, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt, &s.Target); err != nil {
				return err
			}
			if nextRun.Valid {
				t := nextRun.Time.UTC()
				s.NextRunAt = &t
			}
			if lastRun.Valid {
				t := lastRun.Time.UTC()
				s.LastRunAt = &t
			}
			s.ConfigVersion = s.configVersion()
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out, err = visibleAutomationsTx(ctx, tx, userID, spaceID, out, func(row SpaceSchedule) string { return row.ConversationID })
		return err
	})
	return out, err
}

func (db *Database) UpsertSpaceSchedule(ctx context.Context, userID, spaceID string, in SpaceScheduleInput) (SpaceSchedule, error) {
	name := strings.TrimSpace(in.Name)
	prompt := strings.TrimSpace(in.Prompt)
	expr := strings.TrimSpace(in.Schedule)
	if name == "" || prompt == "" || len(prompt) > 32000 || len(expr) > 160 || expr == "" || strings.TrimSpace(in.ConversationID) == "" {
		return SpaceSchedule{}, ErrSpaceInvalid
	}
	if _, err := cleanAgentTitle(&name); err != nil {
		return SpaceSchedule{}, err
	}
	in.Target = strings.TrimSpace(in.Target)
	nextAt, err := NextScheduleTime(expr, time.Now().UTC())
	if err != nil {
		return SpaceSchedule{}, err
	}
	var nextPtr *time.Time
	if in.Enabled {
		nextPtr = &nextAt
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "sched_" + uuid.NewString()
	}
	var out SpaceSchedule
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, err := agentChannelTx(ctx, tx, userID, spaceID, in.ConversationID)
		if err != nil {
			return err
		}
		if !ch.canSend {
			return ch.sendRefused()
		}
		if in.ID != "" {
			prior, err := lockUserScheduleTx(ctx, tx, userID, spaceID, id, in.IfVersion)
			if err != nil {
				return err
			}
			if in.Target == "" {
				in.Target = prior.Target
			}
		}
		if in.Enabled {
			if in.Target == "" {
				return ErrSpaceInvalid
			}
			if _, _, err := agentQueueTargetTx(ctx, tx, userID, "", in.Target, false); err != nil {
				return err
			}
		}
		var nextRun, lastRun sql.NullTime
		err = tx.QueryRowContext(ctx, `INSERT INTO space_schedules(
			id,space_id,conversation_id,name,prompt,schedule_expr,enabled,next_run_at,created_by,updated_at,target_device_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),$10)
			ON CONFLICT(id) DO UPDATE SET
				conversation_id=EXCLUDED.conversation_id,
				name=EXCLUDED.name,
				prompt=EXCLUDED.prompt,
				schedule_expr=EXCLUDED.schedule_expr,
				enabled=EXCLUDED.enabled,
				next_run_at=EXCLUDED.next_run_at,target_device_id=EXCLUDED.target_device_id,
				updated_at=now()
			WHERE space_schedules.space_id=$2 AND space_schedules.created_by=$9
			RETURNING id,space_id,conversation_id,name,prompt,schedule_expr,enabled,
				next_run_at,last_run_at,last_status,last_error,created_by,created_at,updated_at,target_device_id`,
			id, spaceID, in.ConversationID, name, prompt, expr, in.Enabled, nextPtr, userID, in.Target).
			Scan(&out.ID, &out.SpaceID, &out.ConversationID, &out.Name, &out.Prompt, &out.Schedule, &out.Enabled,
				&nextRun, &lastRun, &out.LastStatus, &out.LastError, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt, &out.Target)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if nextRun.Valid {
			t := nextRun.Time.UTC()
			out.NextRunAt = &t
		}
		if lastRun.Valid {
			t := lastRun.Time.UTC()
			out.LastRunAt = &t
		}
		out.ConfigVersion = out.configVersion()
		return nil
	})
	return out, err
}

func (db *Database) DeleteSpaceSchedule(ctx context.Context, userID, spaceID, scheduleID string) error {
	return db.DeleteSpaceScheduleIfCurrent(ctx, userID, spaceID, scheduleID, "")
}

func (db *Database) DeleteSpaceScheduleIfCurrent(ctx context.Context, userID, spaceID, scheduleID, ifVersion string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if ifVersion != "" {
			if _, err := lockUserScheduleTx(ctx, tx, userID, spaceID, scheduleID, ifVersion); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_schedules WHERE id=$1 AND space_id=$2 AND created_by=$3`, scheduleID, spaceID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		return nil
	})
}

func (db *Database) ListSpaceWebhooks(ctx context.Context, userID, spaceID string) ([]SpaceWebhook, error) {
	out := []SpaceWebhook{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,conversation_id,name,event_types,branch_filter,
			prompt_template,enabled,last_triggered_at,created_by,created_at,updated_at
			FROM space_webhooks WHERE space_id=$1 AND created_by=$2 ORDER BY created_at DESC`, spaceID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var w SpaceWebhook
			var events pq.StringArray
			var lastTrig sql.NullTime
			if err := rows.Scan(&w.ID, &w.SpaceID, &w.ConversationID, &w.Name, &events, &w.BranchFilter,
				&w.PromptTemplate, &w.Enabled, &lastTrig, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt); err != nil {
				return err
			}
			w.EventTypes = []string(events)
			if w.EventTypes == nil {
				w.EventTypes = []string{}
			}
			if lastTrig.Valid {
				t := lastTrig.Time.UTC()
				w.LastTriggeredAt = &t
			}
			out = append(out, w)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out, err = visibleAutomationsTx(ctx, tx, userID, spaceID, out, func(row SpaceWebhook) string { return row.ConversationID })
		return err
	})
	return out, err
}

func (db *Database) UpsertSpaceWebhook(ctx context.Context, userID, spaceID string, in SpaceWebhookInput) (SpaceWebhook, error) {
	name := strings.TrimSpace(in.Name)
	template := strings.TrimSpace(in.PromptTemplate)
	if name == "" || template == "" || strings.TrimSpace(in.ConversationID) == "" {
		return SpaceWebhook{}, ErrSpaceInvalid
	}
	id := strings.TrimSpace(in.ID)
	creating := id == ""
	if creating {
		id = "wh_" + uuid.NewString()
	}
	rawSecret := strings.TrimSpace(in.Secret)
	if rawSecret == "" && creating {
		rawSecret = randomHexSecret(24)
	}
	var sealed []byte
	if rawSecret != "" {
		var err error
		sealed, err = db.sealAtRest("space_webhooks", "secret_sealed", id, []byte(rawSecret))
		if err != nil {
			return SpaceWebhook{}, err
		}
	}
	events := in.EventTypes
	if events == nil {
		events = []string{}
	}
	var out SpaceWebhook
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, err := agentChannelTx(ctx, tx, userID, spaceID, in.ConversationID)
		if err != nil {
			return err
		}
		if !ch.canSend {
			return ch.sendRefused()
		}
		var outEvents pq.StringArray
		var lastTrig sql.NullTime
		if creating || len(sealed) > 0 {
			err = tx.QueryRowContext(ctx, `INSERT INTO space_webhooks(
				id,space_id,conversation_id,name,secret_sealed,event_types,branch_filter,prompt_template,enabled,created_by,updated_at)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now())
				ON CONFLICT(id) DO UPDATE SET
					conversation_id=EXCLUDED.conversation_id,
					name=EXCLUDED.name,
					secret_sealed=EXCLUDED.secret_sealed,
					event_types=EXCLUDED.event_types,
					branch_filter=EXCLUDED.branch_filter,
					prompt_template=EXCLUDED.prompt_template,
					enabled=EXCLUDED.enabled,
					updated_at=now()
				WHERE space_webhooks.space_id=$2 AND space_webhooks.created_by=$10
				RETURNING id,space_id,conversation_id,name,event_types,branch_filter,prompt_template,enabled,last_triggered_at,created_by,created_at,updated_at`,
				id, spaceID, in.ConversationID, name, sealed, pq.Array(events), strings.TrimSpace(in.BranchFilter), template, in.Enabled, userID).
				Scan(&out.ID, &out.SpaceID, &out.ConversationID, &out.Name, &outEvents, &out.BranchFilter,
					&out.PromptTemplate, &out.Enabled, &lastTrig, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
		} else {
			err = tx.QueryRowContext(ctx, `UPDATE space_webhooks SET
					conversation_id=$3, name=$4, event_types=$5, branch_filter=$6, prompt_template=$7, enabled=$8, updated_at=now()
				WHERE id=$1 AND space_id=$2 AND created_by=$9
				RETURNING id,space_id,conversation_id,name,event_types,branch_filter,prompt_template,enabled,last_triggered_at,created_by,created_at,updated_at`,
				id, spaceID, in.ConversationID, name, pq.Array(events), strings.TrimSpace(in.BranchFilter), template, in.Enabled, userID).
				Scan(&out.ID, &out.SpaceID, &out.ConversationID, &out.Name, &outEvents, &out.BranchFilter,
					&out.PromptTemplate, &out.Enabled, &lastTrig, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWebhookNotFound
		}
		if err != nil {
			return err
		}
		out.EventTypes = []string(outEvents)
		if lastTrig.Valid {
			t := lastTrig.Time.UTC()
			out.LastTriggeredAt = &t
		}
		if rawSecret != "" {
			out.Secret = rawSecret
		}
		return nil
	})
	return out, err
}

func (db *Database) DeleteSpaceWebhook(ctx context.Context, userID, spaceID, webhookID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_webhooks WHERE id=$1 AND space_id=$2 AND created_by=$3`, webhookID, spaceID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrWebhookNotFound
		}
		return nil
	})
}

func (db *Database) TriggerSpaceWebhook(ctx context.Context, webhookID, eventType, branch, signature string, rawBody []byte) (string, bool, error) {
	var spaceID, convID, name, branchFilter, promptTemplate, createdBy string
	var sealed []byte
	var events pq.StringArray
	var enabled bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT space_id,conversation_id,name,secret_sealed,event_types,branch_filter,prompt_template,enabled,created_by
			FROM space_webhooks WHERE id=$1`, webhookID).
			Scan(&spaceID, &convID, &name, &sealed, &events, &branchFilter, &promptTemplate, &enabled, &createdBy)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWebhookNotFound
		}
		return err
	})
	if err != nil {
		return "", false, err
	}
	if !enabled {
		return "", false, ErrWebhookDisabled
	}
	plainSecret, err := db.openAtRest("space_webhooks", "secret_sealed", webhookID, sealed)
	if err != nil {
		return "", false, err
	}
	if !VerifyWebhookSignature(string(plainSecret), rawBody, signature) {
		return "", false, ErrWebhookSignature
	}
	if !WebhookMatchesFilters([]string(events), branchFilter, eventType, branch) {
		return "", false, nil
	}
	prompt := RenderWebhookPrompt(promptTemplate, eventType, rawBody)
	threadID, err := db.dispatchAutomationPrompt(ctx, createdBy, spaceID, convID, fmt.Sprintf("%s (%s)", name, eventType), prompt)
	if err != nil {
		return "", false, err
	}
	_ = db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_webhooks SET last_triggered_at=now(),updated_at=now() WHERE id=$1`, webhookID)
		return err
	})
	return threadID, true, nil
}

func (db *Database) ListSpaceWorkflowRuns(ctx context.Context, userID, spaceID string) ([]SpaceWorkflowRun, error) {
	out := []SpaceWorkflowRun{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,conversation_id,workflow_id,workflow_name,status,
			COALESCE(thread_id,''),steps_json,pending_approval_json,created_by,started_at,finished_at,target_device_id
			FROM space_workflow_runs WHERE space_id=$1 AND created_by=$2 ORDER BY started_at DESC LIMIT 50`, spaceID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r SpaceWorkflowRun
			var stepsRaw []byte
			var approvalRaw []byte
			var finished sql.NullTime
			if err := rows.Scan(&r.ID, &r.SpaceID, &r.ConversationID, &r.WorkflowID, &r.WorkflowName, &r.Status,
				&r.ThreadID, &stepsRaw, &approvalRaw, &r.CreatedBy, &r.StartedAt, &finished, &r.Target); err != nil {
				return err
			}
			_ = json.Unmarshal(stepsRaw, &r.Steps)
			if r.Steps == nil {
				r.Steps = []WorkflowStep{}
			}
			if len(approvalRaw) > 0 {
				var ap WorkflowApproval
				if json.Unmarshal(approvalRaw, &ap) == nil && ap.StepID != "" {
					r.PendingApproval = &ap
				}
			}
			if finished.Valid {
				t := finished.Time.UTC()
				r.FinishedAt = &t
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out, err = visibleAutomationsTx(ctx, tx, userID, spaceID, out, func(row SpaceWorkflowRun) string { return row.ConversationID })
		return err
	})
	return out, err
}
