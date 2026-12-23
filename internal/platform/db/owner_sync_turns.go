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
	ID        string          `json:"id"`
	State     string          `json:"state"`
	Document  json.RawMessage `json:"document"`
	Change    int64           `json:"change"`
	StartedAt time.Time       `json:"started_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type OwnerAgentTurnPage struct {
	Turns   []OwnerAgentTurn `json:"turns"`
	HasMore bool             `json:"has_more"`
}

type PutOwnerAgentTurnInput struct {
	ID        string
	State     string
	Document  json.RawMessage
	StartedAt time.Time
}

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
		SELECT id, state, document, change, started_at, updated_at FROM owner_agent_turns t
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
		SELECT id, state, document, change, started_at, updated_at FROM owner_agent_turns
		WHERE session_id = $1 AND change > $2 ORDER BY change LIMIT $3`, change)
}

func (db *Database) readOwnerAgentTurns(ctx context.Context, userID, sessionID, query string, from any) (*OwnerAgentTurnPage, error) {
	page := &OwnerAgentTurnPage{Turns: []OwnerAgentTurn{}}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := ownerAgentSessionTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, query, sessionID, from, ownerAgentTurnPageSize+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var turn OwnerAgentTurn
			if err := rows.Scan(&turn.ID, &turn.State, &turn.Document, &turn.Change, &turn.StartedAt, &turn.UpdatedAt); err != nil {
				return err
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

func validOwnerAgentTurn(in PutOwnerAgentTurnInput) bool {
	return in.ID != "" && len(in.ID) <= 128 && in.ID == strings.TrimSpace(in.ID) && ownerAgentTurnStates[in.State] &&
		!in.StartedAt.IsZero() && len(in.Document) <= MaxOwnerAgentTurnBytes &&
		bytes.HasPrefix(bytes.TrimSpace(in.Document), []byte("{")) && json.Valid(in.Document) &&
		!bytes.Contains(in.Document, []byte(`\u0000`))
}

// OwnerAgentNews says which kinds of news saving turns brought, for the owner's phones.
type OwnerAgentNews struct{ NeedsYou, Finished bool }

// PutOwnerAgentTurns saves turns of the owner's own conversation and tells their other devices.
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
		// One writer per account at a time, so changes become visible in order and the total stays true.
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('owner_agent_turns:' || $1, 0))`, userID); err != nil {
			return err
		}
		if err := ownerAgentSessionTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		for _, turn := range turns {
			// An old turn that is saved here for the first time is history, not news.
			var isNews bool
			if err := tx.QueryRowContext(ctx, `
				INSERT INTO owner_agent_turns AS saved (owner_user_id, session_id, id, state, document, byte_size, started_at, state_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, CASE WHEN $7 > now() - interval '1 hour' THEN now() ELSE $7 END)
				ON CONFLICT (session_id, id) DO UPDATE SET state = EXCLUDED.state, document = EXCLUDED.document,
					byte_size = EXCLUDED.byte_size, change = nextval('owner_agent_turns_change_seq'), updated_at = now(),
					state_at = CASE WHEN saved.state = EXCLUDED.state THEN saved.state_at ELSE now() END
				RETURNING state_at = now()
			`, userID, sessionID, turn.ID, turn.State, []byte(turn.Document), len(turn.Document), turn.StartedAt.UTC()).Scan(&isNews); err != nil {
				return err
			}
			news.NeedsYou = news.NeedsYou || isNews && turn.State == "needs_you"
			news.Finished = news.Finished || isNews && (turn.State == "completed" || turn.State == "failed")
		}
		var used int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_size), 0) FROM owner_agent_turns WHERE owner_user_id = $1`, userID).Scan(&used); err != nil {
			return err
		}
		if used > maxOwnerAgentTurnsBytes {
			return ErrOwnerSyncFull
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_agent_sessions SET updated_at = now() WHERE id = $1`, sessionID); err != nil {
			return err
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicConversation, ID: sessionID})
	})
	return news, err
}
