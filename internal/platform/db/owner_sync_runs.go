package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type OwnerRunRequest struct {
	ID          string    `json:"id"`
	ServerID    string    `json:"server_id"`
	OwnerUserID string    `json:"owner_user_id"`
	RequestID   string    `json:"request_id"`
	RequestHash string    `json:"request_hash"`
	SessionID   string    `json:"session_id"`
	WorkspaceID string    `json:"workspace_id"`
	DeviceID    string    `json:"device_id"`
	ActorKind   string    `json:"actor_kind"`
	BotID       *string   `json:"bot_id,omitempty"`
	BotTaskID   *string   `json:"bot_task_id,omitempty"`
	State       string    `json:"state"`
	Revision    int64     `json:"revision"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type CreateOwnerRunInput struct {
	ID          string
	RequestID   string
	RequestHash string
	SessionID   string
	WorkspaceID string
	DeviceID    string
	ActorKind   string
	BotID       string
	BotTaskID   string
	State       string
}

type OwnerRunEvent struct {
	RunID       string          `json:"run_id"`
	Seq         int64           `json:"seq"`
	Kind        string          `json:"kind"`
	PayloadJSON json.RawMessage `json:"payload_json"`
	CreatedAt   time.Time       `json:"created_at"`
}

type AppendOwnerRunEventInput struct {
	Seq         int64           `json:"seq"`
	Kind        string          `json:"kind"`
	PayloadJSON json.RawMessage `json:"payload_json"`
}

func generateRunID() (string, error) {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(buf[:]), nil
}

func scanOwnerRunRequest(scanner interface{ Scan(...any) error }) (*OwnerRunRequest, error) {
	var (
		r         OwnerRunRequest
		botID     sql.NullString
		botTaskID sql.NullString
	)
	if err := scanner.Scan(
		&r.ID, &r.ServerID, &r.OwnerUserID, &r.RequestID, &r.RequestHash,
		&r.SessionID, &r.WorkspaceID, &r.DeviceID, &r.ActorKind,
		&botID, &botTaskID, &r.State, &r.Revision, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if botID.Valid && botID.String != "" {
		v := botID.String
		r.BotID = &v
	}
	if botTaskID.Valid && botTaskID.String != "" {
		v := botTaskID.String
		r.BotTaskID = &v
	}
	return &r, nil
}

// CreateOrReplayOwnerRun creates a run or replays an existing run for (owner_user_id, request_id).
// Returns (run, created, err). If request_id exists with a different request_hash, returns (existing, false, ErrOwnerSyncConflict).
func (db *Database) CreateOrReplayOwnerRun(ctx context.Context, userID string, in CreateOwnerRunInput) (*OwnerRunRequest, bool, error) {
	reqID := strings.TrimSpace(in.RequestID)
	reqHash := strings.TrimSpace(in.RequestHash)
	sessionID := strings.TrimSpace(in.SessionID)
	workspaceID := strings.TrimSpace(in.WorkspaceID)
	deviceID := strings.TrimSpace(in.DeviceID)
	actorKind := strings.TrimSpace(in.ActorKind)
	if actorKind == "" {
		actorKind = "human"
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "accepted"
	}
	if reqID == "" || len(reqID) > 128 || reqHash == "" || len(reqHash) > 256 ||
		sessionID == "" || len(sessionID) > 128 || workspaceID == "" || len(workspaceID) > 128 ||
		deviceID == "" || len(deviceID) > 128 {
		return nil, false, ErrOwnerSyncInvalid
	}
	runID := strings.TrimSpace(in.ID)
	if runID == "" {
		var err error
		runID, err = generateRunID()
		if err != nil {
			return nil, false, err
		}
	}
	if len(runID) > 128 {
		return nil, false, ErrOwnerSyncInvalid
	}
	var botIDArg, botTaskIDArg any
	if strings.TrimSpace(in.BotID) != "" {
		botIDArg = strings.TrimSpace(in.BotID)
	}
	if strings.TrimSpace(in.BotTaskID) != "" {
		botTaskIDArg = strings.TrimSpace(in.BotTaskID)
	}

	var (
		out     *OwnerRunRequest
		created bool
	)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var sessOwner, sessServer string
		sErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_agent_sessions WHERE id = $1`, sessionID).Scan(&sessOwner, &sessServer)
		if errors.Is(sErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if sErr != nil {
			return sErr
		}
		if sessOwner != userID || sessServer != serverID {
			return ErrOwnerSyncForbidden
		}

		existing, findErr := scanOwnerRunRequest(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, request_id, request_hash,
			       session_id, workspace_id, device_id, actor_kind,
			       bot_id, bot_task_id, state, revision, created_at, updated_at
			FROM owner_run_requests
			WHERE owner_user_id = $1 AND request_id = $2
		`, userID, reqID))
		if findErr == nil {
			if existing.RequestHash != reqHash {
				out = existing
				return ErrOwnerSyncConflict
			}
			out = existing
			created = false
			return nil
		}
		if !errors.Is(findErr, sql.ErrNoRows) {
			return findErr
		}

		inserted, insErr := scanOwnerRunRequest(tx.QueryRowContext(ctx, `
			INSERT INTO owner_run_requests (
				id, server_id, owner_user_id, request_id, request_hash,
				session_id, workspace_id, device_id, actor_kind, bot_id, bot_task_id, state
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (owner_user_id, request_id) DO NOTHING
			RETURNING id, server_id, owner_user_id, request_id, request_hash,
			          session_id, workspace_id, device_id, actor_kind,
			          bot_id, bot_task_id, state, revision, created_at, updated_at
		`, runID, serverID, userID, reqID, reqHash, sessionID, workspaceID, deviceID, actorKind, botIDArg, botTaskIDArg, state))
		if errors.Is(insErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerRunRequest(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, request_id, request_hash,
				       session_id, workspace_id, device_id, actor_kind,
				       bot_id, bot_task_id, state, revision, created_at, updated_at
				FROM owner_run_requests
				WHERE owner_user_id = $1 AND request_id = $2
			`, userID, reqID))
			if curErr != nil {
				return curErr
			}
			out = cur
			if cur.RequestHash != reqHash {
				return ErrOwnerSyncConflict
			}
			created = false
			return nil
		}
		if insErr != nil {
			return insErr
		}
		out = inserted
		created = true
		return nil
	})
	return out, created, err
}

func requireRunOwnerTx(ctx context.Context, tx *sql.Tx, userID, runID string) error {
	serverID, err := getOrInitServerIDTx(ctx, tx)
	if err != nil {
		return err
	}
	var ownerID, runServerID string
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_run_requests WHERE id = $1`, runID).Scan(&ownerID, &runServerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOwnerSyncNotFound
	}
	if err != nil {
		return err
	}
	if ownerID != userID || runServerID != serverID {
		return ErrOwnerSyncForbidden
	}
	return nil
}

func (db *Database) AppendOwnerRunEvents(ctx context.Context, userID, runID string, events []AppendOwnerRunEventInput) (int, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" || len(events) == 0 || len(events) > 250 {
		return 0, ErrOwnerSyncInvalid
	}
	type prepared struct {
		seq     int64
		kind    string
		payload json.RawMessage
	}
	items := make([]prepared, 0, len(events))
	for _, ev := range events {
		kind := strings.TrimSpace(ev.Kind)
		if ev.Seq < 1 || kind == "" || len(kind) > 128 {
			return 0, ErrOwnerSyncInvalid
		}
		payload, err := compactOwnerJSONObject(ev.PayloadJSON)
		if err != nil {
			return 0, err
		}
		items = append(items, prepared{seq: ev.Seq, kind: kind, payload: payload})
	}
	inserted := 0
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireRunOwnerTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		for _, item := range items {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO owner_run_events (run_id, seq, kind, payload_json)
				VALUES ($1, $2, $3, $4::jsonb)
				ON CONFLICT (run_id, seq) DO NOTHING
			`, runID, item.seq, item.kind, []byte(item.payload))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				inserted++
			}
		}
		return nil
	})
	return inserted, err
}

func (db *Database) ListOwnerRunEvents(ctx context.Context, userID, runID string, afterSeq int64, limit int) ([]OwnerRunEvent, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" || afterSeq < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	out := []OwnerRunEvent{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireRunOwnerTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT run_id, seq, kind, payload_json, created_at
			FROM owner_run_events
			WHERE run_id = $1 AND seq > $2
			ORDER BY seq ASC
			LIMIT $3
		`, runID, afterSeq, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				ev      OwnerRunEvent
				payload []byte
			)
			if err := rows.Scan(&ev.RunID, &ev.Seq, &ev.Kind, &payload, &ev.CreatedAt); err != nil {
				return err
			}
			ev.PayloadJSON = json.RawMessage(payload)
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}
