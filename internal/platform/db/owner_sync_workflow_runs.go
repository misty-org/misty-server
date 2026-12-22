package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type OwnerWorkflow struct {
	ID                string    `json:"id"`
	ServerID          string    `json:"server_id"`
	OwnerUserID       string    `json:"owner_user_id"`
	BotID             *string   `json:"bot_id,omitempty"`
	TargetDeviceID    string    `json:"target_device_id"`
	TargetWorkspaceID string    `json:"target_workspace_id"`
	Name              string    `json:"name"`
	PayloadBlobID     string    `json:"payload_blob_id"`
	ScheduleCron      string    `json:"schedule_cron"`
	Timezone          string    `json:"timezone"`
	RetryLimit        int       `json:"retry_limit"`
	MissedRunPolicy   string    `json:"missed_run_policy"`
	Enabled           bool      `json:"enabled"`
	Revision          int64     `json:"revision"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type PutOwnerWorkflowInput struct {
	ID                string
	BotID             string
	TargetDeviceID    string
	TargetWorkspaceID string
	Name              string
	PayloadBlobID     string
	ScheduleCron      string
	Timezone          string
	RetryLimit        int
	MissedRunPolicy   string
	Enabled           *bool
	ExpectedRevision  int64
}

type OwnerWorkflowRun struct {
	ID           string    `json:"id"`
	WorkflowID   string    `json:"workflow_id"`
	OwnerUserID  string    `json:"owner_user_id"`
	OccurrenceID string    `json:"occurrence_id"`
	Status       string    `json:"status"`
	Attempts     int       `json:"attempts"`
	ResultBlobID string    `json:"result_blob_id"`
	ErrorCode    string    `json:"error_code"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ClaimOwnerWorkflowRunInput struct {
	ID           string
	OccurrenceID string
	Status       string
	ResultBlobID string
	ErrorCode    string
}

func scanOwnerWorkflow(scanner interface{ Scan(...any) error }) (*OwnerWorkflow, error) {
	var (
		w     OwnerWorkflow
		botID sql.NullString
	)
	if err := scanner.Scan(
		&w.ID, &w.ServerID, &w.OwnerUserID, &botID, &w.TargetDeviceID, &w.TargetWorkspaceID,
		&w.Name, &w.PayloadBlobID, &w.ScheduleCron, &w.Timezone, &w.RetryLimit, &w.MissedRunPolicy,
		&w.Enabled, &w.Revision, &w.CreatedAt, &w.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if botID.Valid && botID.String != "" {
		v := botID.String
		w.BotID = &v
	}
	return &w, nil
}

func (db *Database) ListOwnerWorkflows(ctx context.Context, userID string) ([]OwnerWorkflow, error) {
	out := []OwnerWorkflow{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, bot_id, target_device_id, target_workspace_id,
			       name, payload_blob_id, schedule_cron, timezone, retry_limit, missed_run_policy, enabled, revision, created_at, updated_at
			FROM owner_workflows
			WHERE owner_user_id = $1 AND server_id = $2
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			w, err := scanOwnerWorkflow(rows)
			if err != nil {
				return err
			}
			out = append(out, *w)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerWorkflow(ctx context.Context, userID string, in PutOwnerWorkflowInput) (*OwnerWorkflow, error) {
	id := strings.TrimSpace(in.ID)
	targetDev := strings.TrimSpace(in.TargetDeviceID)
	targetWS := strings.TrimSpace(in.TargetWorkspaceID)
	name := strings.TrimSpace(in.Name)
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	policy := strings.TrimSpace(in.MissedRunPolicy)
	if policy == "" {
		policy = "skip"
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if id == "" || len(id) > 128 || targetDev == "" || len(targetDev) > 128 ||
		targetWS == "" || len(targetWS) > 128 || name == "" || len(name) > 256 ||
		in.RetryLimit < 0 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var botIDArg any
	if strings.TrimSpace(in.BotID) != "" {
		botIDArg = strings.TrimSpace(in.BotID)
	}
	var out *OwnerWorkflow
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_workflows (
					id, server_id, owner_user_id, bot_id, target_device_id, target_workspace_id,
					name, payload_blob_id, schedule_cron, timezone, retry_limit, missed_run_policy, enabled, revision
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, 1)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, bot_id, target_device_id, target_workspace_id,
				          name, payload_blob_id, schedule_cron, timezone, retry_limit, missed_run_policy, enabled, revision, created_at, updated_at
			`, id, serverID, userID, botIDArg, targetDev, targetWS, name, strings.TrimSpace(in.PayloadBlobID), in.ScheduleCron, tz, in.RetryLimit, policy, enabled)
		} else {
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_workflows
				SET bot_id = $4,
					target_device_id = $5,
					target_workspace_id = $6,
					name = $7,
					payload_blob_id = $8,
					schedule_cron = $9,
					timezone = $10,
					retry_limit = $11,
					missed_run_policy = $12,
					enabled = $13,
					revision = revision + 1,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $14
				RETURNING id, server_id, owner_user_id, bot_id, target_device_id, target_workspace_id,
				          name, payload_blob_id, schedule_cron, timezone, retry_limit, missed_run_policy, enabled, revision, created_at, updated_at
			`, id, userID, serverID, botIDArg, targetDev, targetWS, name, strings.TrimSpace(in.PayloadBlobID), in.ScheduleCron, tz, in.RetryLimit, policy, enabled, in.ExpectedRevision)
		}
		w, scanErr := scanOwnerWorkflow(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerWorkflow(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, bot_id, target_device_id, target_workspace_id,
				       name, payload_blob_id, schedule_cron, timezone, retry_limit, missed_run_policy, enabled, revision, created_at, updated_at
				FROM owner_workflows WHERE id = $1
			`, id))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.ServerID != serverID {
				return ErrOwnerSyncForbidden
			}
			out = cur
			return ErrOwnerSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = w
		return nil
	})
	return out, err
}

func scanOwnerWorkflowRun(scanner interface{ Scan(...any) error }) (*OwnerWorkflowRun, error) {
	var r OwnerWorkflowRun
	if err := scanner.Scan(
		&r.ID, &r.WorkflowID, &r.OwnerUserID, &r.OccurrenceID,
		&r.Status, &r.Attempts, &r.ResultBlobID, &r.ErrorCode,
		&r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &r, nil
}

func (db *Database) ListOwnerWorkflowRuns(ctx context.Context, userID, workflowID string) ([]OwnerWorkflowRun, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	out := []OwnerWorkflowRun{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var wfOwner, wfServer string
		wErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_workflows WHERE id = $1`, workflowID).Scan(&wfOwner, &wfServer)
		if errors.Is(wErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if wErr != nil {
			return wErr
		}
		if wfOwner != userID || wfServer != serverID {
			return ErrOwnerSyncForbidden
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, workflow_id, owner_user_id, occurrence_id, status, attempts, result_blob_id, error_code, created_at, updated_at
			FROM owner_workflow_runs
			WHERE owner_user_id = $1 AND workflow_id = $2
			ORDER BY created_at DESC, id ASC
		`, userID, workflowID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanOwnerWorkflowRun(rows)
			if err != nil {
				return err
			}
			out = append(out, *r)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) ClaimOrUpdateOwnerWorkflowRun(ctx context.Context, userID, workflowID string, in ClaimOwnerWorkflowRunInput) (*OwnerWorkflowRun, bool, error) {
	workflowID = strings.TrimSpace(workflowID)
	id := strings.TrimSpace(in.ID)
	occ := strings.TrimSpace(in.OccurrenceID)
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "running"
	}
	if workflowID == "" || id == "" || len(id) > 128 || occ == "" || len(occ) > 128 {
		return nil, false, ErrOwnerSyncInvalid
	}
	var (
		out     *OwnerWorkflowRun
		created bool
	)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var (
			wfOwner, wfServer string
			enabled           bool
		)
		wErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id, enabled FROM owner_workflows WHERE id = $1`, workflowID).Scan(&wfOwner, &wfServer, &enabled)
		if errors.Is(wErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if wErr != nil {
			return wErr
		}
		if wfOwner != userID || wfServer != serverID {
			return ErrOwnerSyncForbidden
		}
		existing, exErr := scanOwnerWorkflowRun(tx.QueryRowContext(ctx, `
			SELECT id, workflow_id, owner_user_id, occurrence_id, status, attempts, result_blob_id, error_code, created_at, updated_at
			FROM owner_workflow_runs
			WHERE workflow_id = $1 AND occurrence_id = $2
		`, workflowID, occ))
		if exErr != nil && !errors.Is(exErr, sql.ErrNoRows) {
			return exErr
		}
		if existing != nil {
			if existing.Status == "completed" || existing.Status == "skipped" {
				out = existing
				created = false
				return nil
			}
			updated, uErr := scanOwnerWorkflowRun(tx.QueryRowContext(ctx, `
				UPDATE owner_workflow_runs
				SET status = $3,
				    attempts = CASE WHEN $3 = 'running' THEN attempts + 1 ELSE attempts END,
				    result_blob_id = CASE WHEN $4 <> '' THEN $4 ELSE result_blob_id END,
				    error_code = CASE WHEN $5 <> '' THEN $5 ELSE error_code END,
				    updated_at = now()
				WHERE id = $1 AND owner_user_id = $2
				RETURNING id, workflow_id, owner_user_id, occurrence_id, status, attempts, result_blob_id, error_code, created_at, updated_at
			`, existing.ID, userID, status, strings.TrimSpace(in.ResultBlobID), strings.TrimSpace(in.ErrorCode)))
			if uErr != nil {
				return uErr
			}
			out = updated
			created = false
			return nil
		}
		if !enabled && (status == "running" || status == "pending") {
			return ErrOwnerSyncConflict
		}
		inserted, iErr := scanOwnerWorkflowRun(tx.QueryRowContext(ctx, `
			INSERT INTO owner_workflow_runs (
				id, workflow_id, owner_user_id, occurrence_id, status, attempts, result_blob_id, error_code
			)
			VALUES ($1, $2, $3, $4, $5, 1, $6, $7)
			RETURNING id, workflow_id, owner_user_id, occurrence_id, status, attempts, result_blob_id, error_code, created_at, updated_at
		`, id, workflowID, userID, occ, status, strings.TrimSpace(in.ResultBlobID), strings.TrimSpace(in.ErrorCode)))
		if iErr != nil {
			return iErr
		}
		out = inserted
		created = true
		return nil
	})
	return out, created, err
}
