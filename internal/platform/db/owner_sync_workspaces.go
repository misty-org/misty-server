package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const MaxOwnerSyncJSONBytes = 65536

var (
	ErrOwnerSyncInvalid   = errors.New("invalid owner sync payload")
	ErrOwnerSyncConflict  = errors.New("owner sync revision or idempotency conflict")
	ErrOwnerSyncNotFound  = errors.New("owner sync record not found")
	ErrOwnerSyncForbidden = errors.New("owner sync access forbidden")
)

type OwnerWorkspace struct {
	ID           string          `json:"id"`
	ServerID     string          `json:"server_id"`
	OwnerUserID  string          `json:"owner_user_id"`
	DeviceID     string          `json:"device_id"`
	Name         string          `json:"name"`
	MetadataJSON json.RawMessage `json:"metadata_json"`
	Revision     int64           `json:"revision"`
	ArchivedAt   *time.Time      `json:"archived_at,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

type PutOwnerWorkspaceInput struct {
	ID               string
	DeviceID         string
	Name             string
	MetadataJSON     json.RawMessage
	ExpectedRevision int64
	Archived         *bool
}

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
	Archived         *bool
	ExpectedRevision int64
}

func compactOwnerJSONObject(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}"), nil
	}
	if len(trimmed) > MaxOwnerSyncJSONBytes {
		return nil, ErrOwnerSyncInvalid
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, ErrOwnerSyncInvalid
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	if buf.Len() > MaxOwnerSyncJSONBytes {
		return nil, ErrOwnerSyncInvalid
	}
	return json.RawMessage(buf.Bytes()), nil
}

func scanOwnerWorkspace(scanner interface{ Scan(...any) error }) (*OwnerWorkspace, error) {
	var (
		w          OwnerWorkspace
		meta       []byte
		archivedAt sql.NullTime
	)
	if err := scanner.Scan(
		&w.ID, &w.ServerID, &w.OwnerUserID, &w.DeviceID, &w.Name, &meta,
		&w.Revision, &archivedAt, &w.CreatedAt, &w.UpdatedAt,
	); err != nil {
		return nil, err
	}
	w.MetadataJSON = json.RawMessage(meta)
	if archivedAt.Valid {
		t := archivedAt.Time
		w.ArchivedAt = &t
	}
	return &w, nil
}

func (db *Database) ListOwnerWorkspaces(ctx context.Context, userID string) ([]OwnerWorkspace, error) {
	out := []OwnerWorkspace{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, device_id, name, metadata_json, revision, archived_at, created_at, updated_at
			FROM owner_workspaces
			WHERE owner_user_id = $1 AND server_id = $2
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			w, err := scanOwnerWorkspace(rows)
			if err != nil {
				return err
			}
			out = append(out, *w)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerWorkspace(ctx context.Context, userID string, in PutOwnerWorkspaceInput) (*OwnerWorkspace, error) {
	id := strings.TrimSpace(in.ID)
	deviceID := strings.TrimSpace(in.DeviceID)
	name := strings.TrimSpace(in.Name)
	if id == "" || len(id) > 128 || deviceID == "" || len(deviceID) > 128 || name == "" || len(name) > 256 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	meta, err := compactOwnerJSONObject(in.MetadataJSON)
	if err != nil {
		return nil, err
	}
	var out *OwnerWorkspace
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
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
				INSERT INTO owner_workspaces (id, server_id, owner_user_id, device_id, name, metadata_json, revision, archived_at)
				VALUES ($1, $2, $3, $4, $5, $6::jsonb, 1, $7)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, device_id, name, metadata_json, revision, archived_at, created_at, updated_at
			`, id, serverID, userID, deviceID, name, []byte(meta), archivedArg)
		} else {
			setArchived := false
			archiveVal := false
			if in.Archived != nil {
				setArchived = true
				archiveVal = *in.Archived
			}
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_workspaces
				SET device_id = $4,
					name = $5,
					metadata_json = $6::jsonb,
					revision = revision + 1,
					archived_at = CASE
						WHEN $8 = false THEN archived_at
						WHEN $9 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $7
				RETURNING id, server_id, owner_user_id, device_id, name, metadata_json, revision, archived_at, created_at, updated_at
			`, id, userID, serverID, deviceID, name, []byte(meta), in.ExpectedRevision, setArchived, archiveVal)
		}
		w, scanErr := scanOwnerWorkspace(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerWorkspace(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, device_id, name, metadata_json, revision, archived_at, created_at, updated_at
				FROM owner_workspaces WHERE id = $1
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
		if in.ExpectedRevision == 0 {
			if _, thrErr := ensureDefaultWorkspaceThreadTx(ctx, tx, serverID, userID, w.ID); thrErr != nil {
				return thrErr
			}
		}
		out = w
		return nil
	})
	return out, err
}

func scanOwnerAgentSession(scanner interface{ Scan(...any) error }) (*OwnerAgentSession, error) {
	var (
		s           OwnerAgentSession
		threadID    sql.NullString
		activeRunID sql.NullString
		archivedAt  sql.NullTime
	)
	if err := scanner.Scan(
		&s.ID, &s.ServerID, &s.OwnerUserID, &s.WorkspaceID, &threadID, &s.DeviceID, &s.EngineID,
		&s.Title, &s.Status, &activeRunID, &s.Revision, &archivedAt, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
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

func (db *Database) ListOwnerAgentSessions(ctx context.Context, userID, workspaceID string, threadIDFilter ...string) ([]OwnerAgentSession, error) {
	threadFilter := ""
	if len(threadIDFilter) > 0 {
		threadFilter = strings.TrimSpace(threadIDFilter[0])
	}
	out := []OwnerAgentSession{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at
			FROM owner_agent_sessions
			WHERE owner_user_id = $1 AND server_id = $2
			  AND ($3 = '' OR workspace_id = $3)
			  AND ($4 = '' OR thread_id = $4)
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID, strings.TrimSpace(workspaceID), threadFilter)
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
	var threadArg any
	if in.ThreadID != nil && strings.TrimSpace(*in.ThreadID) != "" {
		threadArg = strings.TrimSpace(*in.ThreadID)
	}
	var activeRunArg any
	if in.ActiveRunID != nil && strings.TrimSpace(*in.ActiveRunID) != "" {
		activeRunArg = strings.TrimSpace(*in.ActiveRunID)
	}
	var out *OwnerAgentSession
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var wsOwner, wsServer string
		wsErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_workspaces WHERE id = $1`, wsID).Scan(&wsOwner, &wsServer)
		if errors.Is(wsErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if wsErr != nil {
			return wsErr
		}
		if wsOwner != userID || wsServer != serverID {
			return ErrOwnerSyncForbidden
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
				INSERT INTO owner_agent_sessions (id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, $11)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at
			`, id, serverID, userID, wsID, threadArg, deviceID, engineID, in.Title, status, activeRunArg, archivedArg)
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
					archived_at = CASE
						WHEN $11 = false THEN archived_at
						WHEN $12 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					revision = revision + 1,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $13
				RETURNING id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at
			`, id, userID, serverID, wsID, threadArg, deviceID, engineID, in.Title, status, activeRunArg, setArchived, archiveVal, in.ExpectedRevision)
		}
		s, scanErr := scanOwnerAgentSession(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerAgentSession(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, active_run_id, revision, archived_at, created_at, updated_at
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
		return nil
	})
	return out, err
}
