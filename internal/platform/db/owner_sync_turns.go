package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	MaxOwnerAgentTurnBytes  = 512 << 10
	MaxOwnerAgentTurnBatch  = 20
	ownerAgentTurnPageSize  = 30
	maxOwnerAgentTurnsBytes = 512 << 20

	AccountTopicConversation = "conversation"
)

var ErrOwnerSyncFull = errors.New("the account's conversations have used all their storage")

var ownerAgentTurnStates = map[string]bool{
	"running": true, "needs_you": true, "completed": true, "failed": true, "canceled": true,
}

type OwnerAgentTurn struct {
	ID             string          `json:"id"`
	State          string          `json:"state"`
	Document       json.RawMessage `json:"document"`
	DeviceID       string          `json:"device_id,omitempty"`
	ParentTurnID   string          `json:"parent_turn_id,omitempty"`
	JobID          string          `json:"job_id,omitempty"`
	BotID          string          `json:"bot_id,omitempty"`
	TaintPrivate   bool            `json:"taint_private,omitempty"`
	TaintOutside   bool            `json:"taint_outside,omitempty"`
	TaintSources   json.RawMessage `json:"taint_sources,omitempty"`
	TaintSignature string          `json:"taint_signature,omitempty"`
	Change         int64           `json:"change"`
	StartedAt      time.Time       `json:"started_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type OwnerAgentTurnPage struct {
	Turns   []OwnerAgentTurn `json:"turns"`
	HasMore bool             `json:"has_more"`
}

type PutOwnerAgentTurnInput struct {
	ID             string
	State          string
	Document       json.RawMessage
	DeviceID       string
	ParentTurnID   string
	JobID          string
	BotID          string
	TaintPrivate   bool
	TaintOutside   bool
	TaintSources   json.RawMessage
	TaintSignature string
	// StartedBy is kept on the conversation, once.
	StartedBy *StartedBy
	StartedAt time.Time
}

const ownerAgentTurnColumns = `id, state, document, device_id, parent_turn_id, job_id, bot_id,
	taint_private, taint_outside, taint_sources, taint_signature, change, started_at, updated_at`

func ownerAgentSessionTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM owner_agent_sessions WHERE id = $1`, sessionID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != userID) {
		return ErrOwnerSyncNotFound
	}
	return err
}

// ListOwnerAgentTurns reads a conversation's newest turns, or the ones before the turn beforeID, oldest first.
func (db *Database) ListOwnerAgentTurns(ctx context.Context, userID, sessionID, beforeID string) (*OwnerAgentTurnPage, error) {
	page, err := db.readOwnerAgentTurns(ctx, userID, sessionID, `
		SELECT `+ownerAgentTurnColumns+` FROM owner_agent_turns t
		WHERE session_id = $1 AND ($2 = '' OR (started_at, id) < (
			SELECT started_at, id FROM owner_agent_turns WHERE session_id = $1 AND id = $2))
		ORDER BY started_at DESC, id DESC LIMIT $3`, beforeID)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(page.Turns)-1; i < j; i, j = i+1, j-1 {
		page.Turns[i], page.Turns[j] = page.Turns[j], page.Turns[i]
	}
	return page, nil
}

// ListOwnerAgentTurnChanges reads the turns written after change, in the order they were written.
func (db *Database) ListOwnerAgentTurnChanges(ctx context.Context, userID, sessionID string, change int64) (*OwnerAgentTurnPage, error) {
	if change < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	return db.readOwnerAgentTurns(ctx, userID, sessionID, `
		SELECT `+ownerAgentTurnColumns+` FROM owner_agent_turns
		WHERE session_id = $1 AND change > $2 ORDER BY change LIMIT $3`, change)
}

func (db *Database) readOwnerAgentTurns(ctx context.Context, userID, sessionID, query string, from any) (*OwnerAgentTurnPage, error) {
	page := &OwnerAgentTurnPage{Turns: []OwnerAgentTurn{}}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := ownerAgentSessionTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		if err := runSeesWorkTx(ctx, tx, workOfChat, sessionID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, query, sessionID, from, ownerAgentTurnPageSize+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var turn OwnerAgentTurn
			var sources []byte
			if err := rows.Scan(&turn.ID, &turn.State, &turn.Document, &turn.DeviceID, &turn.ParentTurnID,
				&turn.JobID, &turn.BotID, &turn.TaintPrivate, &turn.TaintOutside, &sources, &turn.TaintSignature,
				&turn.Change, &turn.StartedAt, &turn.UpdatedAt); err != nil {
				return err
			}
			if len(sources) > 0 && string(sources) != "[]" {
				turn.TaintSources = json.RawMessage(sources)
			}
			page.Turns = append(page.Turns, turn)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(page.Turns) > ownerAgentTurnPageSize {
		page.Turns, page.HasMore = page.Turns[:ownerAgentTurnPageSize], true
	}
	return page, nil
}

func normalizeTaintSources(raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(`[]`), true
	}
	if len(trimmed) > 32<<10 || !bytes.HasPrefix(trimmed, []byte("[")) || !json.Valid(trimmed) {
		return nil, false
	}
	return trimmed, true
}

func validOwnerAgentTurn(in PutOwnerAgentTurnInput) bool {
	if _, ok := normalizeTaintSources(in.TaintSources); !ok {
		return false
	}
	return in.ID != "" && len(in.ID) <= 128 && in.ID == strings.TrimSpace(in.ID) && ownerAgentTurnStates[in.State] &&
		len(in.DeviceID) <= 128 && len(in.ParentTurnID) <= 128 && len(in.JobID) <= 128 && len(in.BotID) <= 128 &&
		len(in.TaintSignature) <= 8192 &&
		!in.StartedAt.IsZero() && len(in.Document) <= MaxOwnerAgentTurnBytes &&
		bytes.HasPrefix(bytes.TrimSpace(in.Document), []byte("{")) && json.Valid(in.Document) &&
		!bytes.Contains(in.Document, []byte(`\u0000`))
}

// OfflineForkTitle builds the canonical title for an offline-diverged conversation branch.
func OfflineForkTitle(deviceName string) string {
	name := strings.TrimSpace(deviceName)
	if name == "" {
		name = "another device"
	}
	return "Continued offline on " + name
}

// DetectParentDivergence reports whether a turn's parent_turn_id already has a different child.
func DetectParentDivergence(existingChildren map[string]string, parentTurnID, turnID string) bool {
	if parentTurnID == "" {
		return false
	}
	child, exists := existingChildren[parentTurnID]
	return exists && child != "" && child != turnID
}

// OwnerAgentNews says which kinds of news saving turns brought, plus any offline fork created.
type OwnerAgentNews struct {
	NeedsYou        bool
	Failed          bool
	Completed       bool
	Finished        bool
	HostDeviceID    string
	ForkedSessionID string
	ForkedTitle     string
}

func forkDivergedSessionTx(ctx context.Context, tx *sql.Tx, userID, sourceSessionID, deviceID string) (string, string, error) {
	var serverID, workspaceID, engineID, sourceDeviceID string
	var threadID sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT server_id, workspace_id, thread_id, device_id, engine_id
		FROM owner_agent_sessions WHERE id = $1 AND owner_user_id = $2`,
		sourceSessionID, userID).Scan(&serverID, &workspaceID, &threadID, &sourceDeviceID, &engineID); err != nil {
		return "", "", err
	}
	branchDeviceID := strings.TrimSpace(deviceID)
	if branchDeviceID == "" {
		branchDeviceID = sourceDeviceID
	}
	var deviceName string
	if branchDeviceID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT name FROM account_devices WHERE user_id = $1 AND device_id = $2`,
			userID, branchDeviceID).Scan(&deviceName)
	}
	if deviceName == "" {
		deviceName = branchDeviceID
	}
	title := OfflineForkTitle(deviceName)
	forkID := "sess_branch_" + uuid.NewString()
	var threadArg any
	if threadID.Valid && threadID.String != "" {
		threadArg = threadID.String
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO owner_agent_sessions (id, server_id, owner_user_id, workspace_id, thread_id, device_id, engine_id, title, status, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'idle', 1)
	`, forkID, serverID, userID, workspaceID, threadArg, branchDeviceID, engineID, title); err != nil {
		return "", "", err
	}
	return forkID, title, nil
}

// PutOwnerAgentTurns saves turns of the owner's own conversation and automatically forks a new
// session if a turn's parent_turn_id already has a different child (offline divergence).
func (db *Database) PutOwnerAgentTurns(ctx context.Context, userID, sessionID string, turns []PutOwnerAgentTurnInput) (OwnerAgentNews, error) {
	var news OwnerAgentNews
	if len(turns) == 0 || len(turns) > MaxOwnerAgentTurnBatch {
		return news, ErrOwnerSyncInvalid
	}
	for _, turn := range turns {
		if !validOwnerAgentTurn(turn) {
			return news, ErrOwnerSyncInvalid
		}
	}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('owner_agent_turns:' || $1, 0))`, userID); err != nil {
			return err
		}
		if err := ownerAgentSessionTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		activeSession := sessionID
		touched := map[string]bool{}
		for _, turn := range turns {
			parentID := strings.TrimSpace(turn.ParentTurnID)
			if parentID != "" && activeSession == sessionID {
				var existingChild string
				err := tx.QueryRowContext(ctx, `SELECT id FROM owner_agent_turns
					WHERE session_id = $1 AND parent_turn_id = $2 AND id <> $3 LIMIT 1`,
					sessionID, parentID, turn.ID).Scan(&existingChild)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if existingChild != "" {
					forkID, forkTitle, fErr := forkDivergedSessionTx(ctx, tx, userID, sessionID, turn.DeviceID)
					if fErr != nil {
						return fErr
					}
					activeSession = forkID
					news.ForkedSessionID = forkID
					news.ForkedTitle = forkTitle
				}
			}
			sources, _ := normalizeTaintSources(turn.TaintSources)
			var isNews bool
			if err := tx.QueryRowContext(ctx, `
				INSERT INTO owner_agent_turns AS saved (
					owner_user_id, session_id, id, state, document, byte_size,
					device_id, parent_turn_id, job_id, bot_id,
					taint_private, taint_outside, taint_sources, taint_signature,
					started_at, state_at
				)
				VALUES (
					$1, $2, $3, $4, $5, $6,
					$7, $8, $9, $10,
					$11, $12, $13::jsonb, $14,
					$15, CASE WHEN $15 > now() - interval '1 hour' THEN now() ELSE $15 END
				)
				ON CONFLICT (session_id, id) DO UPDATE SET state = EXCLUDED.state, document = EXCLUDED.document,
					byte_size = EXCLUDED.byte_size, device_id = COALESCE(NULLIF(EXCLUDED.device_id,''), saved.device_id),
					parent_turn_id = COALESCE(NULLIF(EXCLUDED.parent_turn_id,''), saved.parent_turn_id),
					job_id = COALESCE(NULLIF(EXCLUDED.job_id,''), saved.job_id),
					bot_id = COALESCE(NULLIF(EXCLUDED.bot_id,''), saved.bot_id),
					taint_private = EXCLUDED.taint_private, taint_outside = EXCLUDED.taint_outside,
					taint_sources = EXCLUDED.taint_sources, taint_signature = EXCLUDED.taint_signature,
					change = nextval('owner_agent_turns_change_seq'), updated_at = now(),
					state_at = CASE WHEN saved.state = EXCLUDED.state THEN saved.state_at ELSE now() END
				RETURNING state_at = now()
			`, userID, activeSession, turn.ID, turn.State, []byte(turn.Document), len(turn.Document),
				strings.TrimSpace(turn.DeviceID), parentID, strings.TrimSpace(turn.JobID), strings.TrimSpace(turn.BotID),
				turn.TaintPrivate, turn.TaintOutside, string(sources), strings.TrimSpace(turn.TaintSignature),
				turn.StartedAt.UTC()).Scan(&isNews); err != nil {
				return err
			}
			touched[activeSession] = true
			if isNews {
				turnDeviceID := strings.TrimSpace(turn.DeviceID)
				switch turn.State {
				case "needs_you":
					news.NeedsYou = true
					if turnDeviceID != "" {
						news.HostDeviceID = turnDeviceID
					}
				case "failed":
					news.Failed = true
					news.Finished = true
					if turnDeviceID != "" && !news.NeedsYou {
						news.HostDeviceID = turnDeviceID
					}
				case "completed":
					news.Completed = true
					news.Finished = true
					if turnDeviceID != "" && news.HostDeviceID == "" {
						news.HostDeviceID = turnDeviceID
					}
				}
			}
			if startedBy, err := startedByArg(turn.StartedBy); err != nil {
				return err
			} else if startedBy != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE owner_agent_sessions SET started_by=$2::jsonb WHERE id=$1 AND started_by IS NULL`, activeSession, startedBy); err != nil {
					return err
				}
			}
			if isNews && (turn.State == "completed" || turn.State == "failed") {
				if err := noteBotAnswerTx(ctx, tx, userID, activeSession, turn); err != nil {
					return err
				}
			}
			if err := rememberChatTx(ctx, tx, userID, activeSession, turn); err != nil {
				return err
			}
		}
		if (news.NeedsYou || news.Failed || news.Finished) && news.HostDeviceID == "" {
			var sessionDeviceID string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(device_id, '') FROM owner_agent_sessions WHERE id = $1`, activeSession).Scan(&sessionDeviceID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			news.HostDeviceID = strings.TrimSpace(sessionDeviceID)
		}
		var used int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_size), 0) FROM owner_agent_turns WHERE owner_user_id = $1`, userID).Scan(&used); err != nil {
			return err
		}
		if used > maxOwnerAgentTurnsBytes {
			return ErrOwnerSyncFull
		}
		for sid := range touched {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_agent_sessions SET updated_at = now() WHERE id = $1`, sid); err != nil {
				return err
			}
			if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicConversation, ID: sid}); err != nil {
				return err
			}
			if err := notifySharedBuildChatViewersTx(ctx, tx, sid); err != nil {
				return err
			}
		}
		return nil
	})
	return news, err
}
