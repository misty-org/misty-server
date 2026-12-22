package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type OwnerBot struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"server_id"`
	OwnerUserID  string     `json:"owner_user_id"`
	HomeDeviceID string     `json:"home_device_id"`
	Name         string     `json:"name"`
	Avatar       string     `json:"avatar"`
	ThreadID     string     `json:"thread_id"`
	Revision     int64      `json:"revision"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type PutOwnerBotInput struct {
	ID               string
	HomeDeviceID     string
	Name             string
	Avatar           string
	ThreadID         string
	ExpectedRevision int64
	Archived         *bool
}

type OwnerBotDelegation struct {
	ID                   string          `json:"id"`
	BotID                string          `json:"bot_id"`
	OwnerUserID          string          `json:"owner_user_id"`
	ParentRequestID      string          `json:"parent_request_id"`
	ChildRequestID       string          `json:"child_request_id"`
	ChildDeviceID        string          `json:"child_device_id"`
	ChildWorkspaceID     string          `json:"child_workspace_id"`
	ChildSessionID       string          `json:"child_session_id"`
	ChildRunID           string          `json:"child_run_id"`
	PayloadBlobID        string          `json:"payload_blob_id"`
	Status               string          `json:"status"`
	ResultBlobID         string          `json:"result_blob_id"`
	ErrorCode            string          `json:"error_code"`
	PendingApprovalsJSON json.RawMessage `json:"pending_approvals"`
	Revision             int64           `json:"revision"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

type PutOwnerBotDelegationInput struct {
	ID                   string
	ParentRequestID      string
	ChildRequestID       string
	ChildDeviceID        string
	ChildWorkspaceID     string
	ChildSessionID       string
	ChildRunID           string
	PayloadBlobID        string
	Status               string
	ResultBlobID         string
	ErrorCode            string
	PendingApprovalsJSON json.RawMessage
	ExpectedRevision     int64
}

func scanOwnerBot(scanner interface{ Scan(...any) error }) (*OwnerBot, error) {
	var (
		b          OwnerBot
		archivedAt sql.NullTime
	)
	if err := scanner.Scan(
		&b.ID, &b.ServerID, &b.OwnerUserID, &b.HomeDeviceID, &b.Name, &b.Avatar,
		&b.ThreadID, &b.Revision, &archivedAt, &b.CreatedAt, &b.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if archivedAt.Valid {
		t := archivedAt.Time
		b.ArchivedAt = &t
	}
	return &b, nil
}

func (db *Database) ListOwnerBots(ctx context.Context, userID string) ([]OwnerBot, error) {
	out := []OwnerBot{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			FROM owner_bots
			WHERE owner_user_id = $1 AND server_id = $2
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanOwnerBot(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerBot(ctx context.Context, userID string, in PutOwnerBotInput) (*OwnerBot, error) {
	id := strings.TrimSpace(in.ID)
	homeDevice := strings.TrimSpace(in.HomeDeviceID)
	name := strings.TrimSpace(in.Name)
	threadID := strings.TrimSpace(in.ThreadID)
	if id == "" || len(id) > 128 || homeDevice == "" || len(homeDevice) > 128 ||
		name == "" || len(name) > 256 || threadID == "" || len(threadID) > 128 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var archivedArg any
		if in.Archived != nil && *in.Archived {
			archivedArg = time.Now().UTC()
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_bots (id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			`, id, serverID, userID, homeDevice, name, in.Avatar, threadID, archivedArg)
		} else {
			setArchived := in.Archived != nil
			archiveVal := setArchived && *in.Archived
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_bots
				SET home_device_id = $4,
					name = $5,
					avatar = $6,
					thread_id = $7,
					revision = revision + 1,
					archived_at = CASE
						WHEN $9 = false THEN archived_at
						WHEN $10 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $8
				RETURNING id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			`, id, userID, serverID, homeDevice, name, in.Avatar, threadID, in.ExpectedRevision, setArchived, archiveVal)
		}
		b, scanErr := scanOwnerBot(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerBot(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
				FROM owner_bots WHERE id = $1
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
		out = b
		return nil
	})
	return out, err
}

func scanOwnerBotDelegation(scanner interface{ Scan(...any) error }) (*OwnerBotDelegation, error) {
	var (
		d            OwnerBotDelegation
		approvalsRaw []byte
	)
	if err := scanner.Scan(
		&d.ID, &d.BotID, &d.OwnerUserID, &d.ParentRequestID, &d.ChildRequestID,
		&d.ChildDeviceID, &d.ChildWorkspaceID, &d.ChildSessionID, &d.ChildRunID,
		&d.PayloadBlobID, &d.Status, &d.ResultBlobID, &d.ErrorCode, &approvalsRaw,
		&d.Revision, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(approvalsRaw) == 0 {
		d.PendingApprovalsJSON = json.RawMessage("[]")
	} else {
		d.PendingApprovalsJSON = json.RawMessage(approvalsRaw)
	}
	return &d, nil
}

func (db *Database) ListOwnerBotDelegations(ctx context.Context, userID, botID string) ([]OwnerBotDelegation, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	out := []OwnerBotDelegation{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var botOwner, botServer string
		bErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_bots WHERE id = $1`, botID).Scan(&botOwner, &botServer)
		if errors.Is(bErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if bErr != nil {
			return bErr
		}
		if botOwner != userID || botServer != serverID {
			return ErrOwnerSyncForbidden
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, bot_id, owner_user_id, parent_request_id, child_request_id,
			       child_device_id, child_workspace_id, child_session_id, child_run_id,
			       payload_blob_id, status, result_blob_id, error_code, pending_approvals_json,
			       revision, created_at, updated_at
			FROM owner_bot_delegations
			WHERE owner_user_id = $1 AND bot_id = $2
			ORDER BY created_at DESC, id ASC
		`, userID, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanOwnerBotDelegation(rows)
			if err != nil {
				return err
			}
			out = append(out, *d)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerBotDelegation(ctx context.Context, userID, botID string, in PutOwnerBotDelegationInput) (*OwnerBotDelegation, error) {
	botID = strings.TrimSpace(botID)
	id := strings.TrimSpace(in.ID)
	parentReq := strings.TrimSpace(in.ParentRequestID)
	childReq := strings.TrimSpace(in.ChildRequestID)
	childDev := strings.TrimSpace(in.ChildDeviceID)
	childWS := strings.TrimSpace(in.ChildWorkspaceID)
	childSess := strings.TrimSpace(in.ChildSessionID)
	childRun := strings.TrimSpace(in.ChildRunID)
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "accepted"
	}
	if botID == "" || id == "" || len(id) > 128 || parentReq == "" || childDev == "" ||
		childWS == "" || childSess == "" || childRun == "" || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	approvalsJSON := in.PendingApprovalsJSON
	if len(approvalsJSON) == 0 || !json.Valid(approvalsJSON) {
		approvalsJSON = json.RawMessage("[]")
	}
	var out *OwnerBotDelegation
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var botOwner, botServer string
		bErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_bots WHERE id = $1`, botID).Scan(&botOwner, &botServer)
		if errors.Is(bErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if bErr != nil {
			return bErr
		}
		if botOwner != userID || botServer != serverID {
			return ErrOwnerSyncForbidden
		}
		if in.ExpectedRevision == 0 && childReq != "" {
			existingByReq, reqErr := scanOwnerBotDelegation(tx.QueryRowContext(ctx, `
				SELECT id, bot_id, owner_user_id, parent_request_id, child_request_id,
				       child_device_id, child_workspace_id, child_session_id, child_run_id,
				       payload_blob_id, status, result_blob_id, error_code, pending_approvals_json,
				       revision, created_at, updated_at
				FROM owner_bot_delegations
				WHERE owner_user_id = $1 AND bot_id = $2 AND child_request_id = $3
			`, userID, botID, childReq))
			if reqErr == nil && existingByReq != nil {
				out = existingByReq
				return nil
			}
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_bot_delegations (
					id, bot_id, owner_user_id, parent_request_id, child_request_id,
					child_device_id, child_workspace_id, child_session_id, child_run_id,
					payload_blob_id, status, result_blob_id, error_code, pending_approvals_json, revision
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, 1)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, bot_id, owner_user_id, parent_request_id, child_request_id,
				          child_device_id, child_workspace_id, child_session_id, child_run_id,
				          payload_blob_id, status, result_blob_id, error_code, pending_approvals_json,
				          revision, created_at, updated_at
			`, id, botID, userID, parentReq, childReq, childDev, childWS, childSess, childRun,
				strings.TrimSpace(in.PayloadBlobID), status, strings.TrimSpace(in.ResultBlobID), strings.TrimSpace(in.ErrorCode), string(approvalsJSON))
		} else {
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_bot_delegations
				SET status = $4,
				    result_blob_id = CASE WHEN $5 <> '' THEN $5 ELSE result_blob_id END,
				    error_code = $6,
				    pending_approvals_json = $7::jsonb,
				    revision = revision + 1,
				    updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND bot_id = $3 AND revision = $8
				RETURNING id, bot_id, owner_user_id, parent_request_id, child_request_id,
				          child_device_id, child_workspace_id, child_session_id, child_run_id,
				          payload_blob_id, status, result_blob_id, error_code, pending_approvals_json,
				          revision, created_at, updated_at
			`, id, userID, botID, status, strings.TrimSpace(in.ResultBlobID), strings.TrimSpace(in.ErrorCode), string(approvalsJSON), in.ExpectedRevision)
		}
		d, scanErr := scanOwnerBotDelegation(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerBotDelegation(tx.QueryRowContext(ctx, `
				SELECT id, bot_id, owner_user_id, parent_request_id, child_request_id,
				       child_device_id, child_workspace_id, child_session_id, child_run_id,
				       payload_blob_id, status, result_blob_id, error_code, pending_approvals_json,
				       revision, created_at, updated_at
				FROM owner_bot_delegations WHERE id = $1
			`, id))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.BotID != botID {
				return ErrOwnerSyncForbidden
			}
			out = cur
			return ErrOwnerSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = d
		return nil
	})
	return out, err
}
