package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var (
	ErrOwnerSyncInvalid   = errors.New("invalid owner sync payload")
	ErrOwnerSyncConflict  = errors.New("owner sync revision or idempotency conflict")
	ErrOwnerSyncNotFound  = errors.New("owner sync record not found")
	ErrOwnerSyncForbidden = errors.New("owner sync access forbidden")
)

type OwnerAgentSession struct {
	ID          string     `json:"id"`
	ServerID    string     `json:"server_id"`
	OwnerUserID string     `json:"owner_user_id"`
	WorkspaceID string     `json:"workspace_id"`
	ThreadID    *string    `json:"thread_id,omitempty"`
	DeviceID    string     `json:"device_id"`
	EngineID    string     `json:"engine_id"`
	Title       string     `json:"title"`
	Status      string     `json:"status"`
	ActiveRunID *string    `json:"active_run_id,omitempty"`
	StartedBy   *StartedBy `json:"started_by,omitempty"`
	Revision    int64      `json:"revision"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type PutOwnerAgentSessionInput struct {
	ID               string
	WorkspaceID      string
	ThreadID         *string
	DeviceID         string
	EngineID         string
	Title            string
	Status           string
	ActiveRunID      *string
	StartedBy        *StartedBy
	Archived         *bool
	ExpectedRevision int64
}

func scanOwnerAgentSession(scanner interface{ Scan(...any) error }) (*OwnerAgentSession, error) {
	var (
		s           OwnerAgentSession
		threadID    sql.NullString
		activeRunID sql.NullString
		archivedAt  sql.NullTime
		startedBy   []byte
	)
	if err := scanner.Scan(
		&s.ID, &s.ServerID, &s.OwnerUserID, &s.WorkspaceID, &threadID, &s.DeviceID, &s.EngineID,
		&s.Title, &s.Status, &activeRunID, &s.Revision, &archivedAt, &s.CreatedAt, &s.UpdatedAt, &startedBy,
	); err != nil {
		return nil, err
	}
	if err := readStartedBy(startedBy, &s.StartedBy); err != nil {
		return nil, err
	}
	if threadID.Valid && threadID.String != "" {
		v := threadID.String
		s.ThreadID = &v
	}
	if activeRunID.Valid && activeRunID.String != "" {
		v := activeRunID.String
		s.ActiveRunID = &v
	}
	if archivedAt.Valid {
		t := archivedAt.Time
		s.ArchivedAt = &t
	}
	return &s, nil
}

// ListOwnerAgentSessions lists chats of agents. A Bot's conversations are only listed when their workspace is asked for.
func (db *Database) ListOwnerAgentSessions(ctx context.Context, userID, workspaceID string, threadIDFilter ...string) ([]OwnerAgentSession, error) {
	threadFilter := ""
	if len(threadIDFilter) > 0 {
		threadFilter = strings.TrimSpace(threadIDFilter[0])
	}
	out := []OwnerAgentSession{}
	spaces, family := runWorkArgs(ctx)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at, started_by
			FROM owner_agent_sessions
			WHERE owner_user_id = $1 AND server_id = $2
			  AND (workspace_id = $3 OR ($3 = '' AND workspace_id NOT LIKE 'bot:%'))
			  AND ($4 = '' OR thread_id = $4)`+workOfChat.ownWorkSQL("owner_agent_sessions.id", "$5", "$6")+`
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID, strings.TrimSpace(workspaceID), threadFilter, spaces, family)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			s, err := scanOwnerAgentSession(rows)
			if err != nil {
				return err
			}
			out = append(out, *s)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerAgentSession(ctx context.Context, userID string, in PutOwnerAgentSessionInput) (*OwnerAgentSession, error) {
	id := strings.TrimSpace(in.ID)
	wsID := strings.TrimSpace(in.WorkspaceID)
	deviceID := strings.TrimSpace(in.DeviceID)
	engineID := strings.TrimSpace(in.EngineID)
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "idle"
	}
	if id == "" || len(id) > 128 || wsID == "" || len(wsID) > 128 || deviceID == "" || len(deviceID) > 128 ||
		engineID == "" || len(engineID) > 128 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	startedBy, err := startedByArg(in.StartedBy)
	if err != nil {
		return nil, err
	}
	var threadArg any
	if in.ThreadID != nil && strings.TrimSpace(*in.ThreadID) != "" {
		threadArg = strings.TrimSpace(*in.ThreadID)
	}
	var activeRunArg any
	if in.ActiveRunID != nil && strings.TrimSpace(*in.ActiveRunID) != "" {
		activeRunArg = strings.TrimSpace(*in.ActiveRunID)
	}
	var out *OwnerAgentSession
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if err := claimOwnerWorkspaceTx(ctx, tx, serverID, userID, wsID); err != nil {
			return err
		}
		if threadArg == nil && in.ExpectedRevision == 0 {
			defThread, tErr := ensureDefaultWorkspaceThreadTx(ctx, tx, serverID, userID, wsID)
			if tErr != nil {
				return tErr
			}
			threadArg = defThread.ID
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			var archivedArg any
			if in.Archived != nil && *in.Archived {
				archivedArg = time.Now().UTC()
			}
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_agent_sessions (id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, started_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, $11, $12)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at, started_by
			`, id, serverID, userID, wsID, threadArg, deviceID, engineID, in.Title, status, activeRunArg, archivedArg, startedBy)
		} else {
			setArchived := in.Archived != nil
			archiveVal := setArchived && *in.Archived
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_agent_sessions
				SET workspace_id = $4,
					thread_id = COALESCE($5, thread_id),
					device_id = $6,
					engine_id = $7,
					title = $8,
					status = $9,
					active_run_id = $10,
					started_by = COALESCE($14::jsonb, started_by),
					archived_at = CASE
						WHEN $11 = false THEN archived_at
						WHEN $12 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					revision = revision + 1,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $13
				RETURNING id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at, started_by
			`, id, userID, serverID, wsID, threadArg, deviceID, engineID, in.Title, status, activeRunArg, setArchived, archiveVal, in.ExpectedRevision, startedBy)
		}
		s, scanErr := scanOwnerAgentSession(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerAgentSession(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at, started_by
				FROM owner_agent_sessions WHERE id = $1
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
		out = s
		if s.ArchivedAt != nil {
			if err := revokeSharedBuildChatTx(ctx, tx, userID, s.ID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chats SET title = $2, engine_id = $3, updated_at = now() WHERE session_id = $1 AND owner_user_id = $4`,
				s.ID, sharedBuildChatTitle(s.Title), s.EngineID, userID); err != nil {
				return err
			}
			if err := notifySharedBuildChatViewersTx(ctx, tx, s.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}
