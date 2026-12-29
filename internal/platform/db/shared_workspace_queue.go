package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	// SharedClaim is how long a computer keeps its turn without a word.
	SharedClaim = 60 * time.Second
	// SharedAway is how long the queue waits for a computer that went offline.
	SharedAway = 20 * time.Second
	// sharedSilent is how long it waits for one that is online and doesn't take its turn.
	sharedSilent = 90 * time.Second

	maxSharedQueue    = 100
	maxSharedMessage  = 100_000
	maxSharedDocument = 512 << 10
)

// sharedStops are the ways a turn can end that leave the project in a state somebody has to look at.
var sharedStops = []string{"pull_failed", "push_failed", "secret_found"}

type SharedTurn struct {
	ID         string          `json:"id"`
	ChatID     string          `json:"chat_id"`
	UserID     string          `json:"user_id"`
	DeviceID   string          `json:"device_id"`
	EngineID   string          `json:"engine_id"`
	Text       string          `json:"text"`
	State      string          `json:"state"`
	Reason     string          `json:"reason"`
	CanceledBy string          `json:"canceled_by"`
	Position   int64           `json:"position"`
	Document   json.RawMessage `json:"document"`
	Commit     string          `json:"commit"`
	Change     int64           `json:"change"`
	CreatedAt  time.Time       `json:"created_at"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

const sharedTurnSQL = `SELECT t.id,t.chat_id,COALESCE(t.user_id,''),t.device_id,t.engine_id,t.body,t.state,t.reason,COALESCE(t.canceled_by,''),t.position,
	t.document,t.commit_id,t.change,t.created_at,t.started_at,t.finished_at FROM space_shared_turns t`

func scanSharedTurn(row interface{ Scan(...any) error }) (SharedTurn, error) {
	var out SharedTurn
	var document []byte
	err := row.Scan(&out.ID, &out.ChatID, &out.UserID, &out.DeviceID, &out.EngineID, &out.Text, &out.State, &out.Reason, &out.CanceledBy, &out.Position,
		&document, &out.Commit, &out.Change, &out.CreatedAt, &out.StartedAt, &out.FinishedAt)
	if out.Document = json.RawMessage(document); len(document) == 0 {
		out.Document = json.RawMessage("null")
	}
	return out, err
}

func validSharedDocument(raw json.RawMessage) bool {
	return len(raw) <= maxSharedDocument && (len(raw) == 0 || json.Valid(raw))
}

func documentOrNull(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return string(raw)
}

// sharedHeld is a shared workspace nobody else can change until the transaction ends. Everything about its queue goes
// through one, so what happens in it happens in one order.
type sharedHeld struct {
	ID           string
	SpaceID      string
	SetupVersion int
	EngineID     string
	CreatedBy    string
	State        string
	Archived     bool
}

type sharedNote struct {
	ChatID string
	TurnID string
	Change int64
	State  string
	Stop   bool
}

func (n sharedNote) payload(workspaceID string) map[string]any {
	payload := map[string]any{"workspace_id": workspaceID, "change": n.Change}
	if n.TurnID != "" {
		payload["chat_id"], payload["turn_id"], payload["state"], payload["stop"] = n.ChatID, n.TurnID, n.State, n.Stop
	} else if n.ChatID != "" {
		payload["chat_id"] = n.ChatID
	}
	return payload
}

func holdSharedTx(ctx context.Context, tx *sql.Tx, spaceID, id string) (*sharedHeld, error) {
	w := &sharedHeld{ID: id, SpaceID: spaceID}
	err := tx.QueryRowContext(ctx, `SELECT setup_version,engine_id,COALESCE(created_by,''),state,archived_at IS NOT NULL FROM space_shared_workspaces
		WHERE id=$1 AND space_id=$2 FOR UPDATE`, id, spaceID).Scan(&w.SetupVersion, &w.EngineID, &w.CreatedBy, &w.State, &w.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return w, err
}

// inShared runs one change to a shared workspace, for somebody who is in its Space.
func (db *Database) inShared(ctx context.Context, userID, spaceID, id string, change func(*sql.Tx, *sharedHeld) error) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		held, err := holdSharedTx(ctx, tx, spaceID, id)
		if err != nil {
			return err
		}
		return change(tx, held)
	})
}

func (w *sharedHeld) changeTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var change int64
	err := tx.QueryRowContext(ctx, `UPDATE space_shared_workspaces SET last_change=last_change+1 WHERE id=$1 RETURNING last_change`, w.ID).Scan(&change)
	return change, err
}

func (w *sharedHeld) tellTx(ctx context.Context, tx *sql.Tx, userID string, note sharedNote) error {
	_, err := recordSpaceEventTx(ctx, tx, w.SpaceID, userID, SharedWorkspaceEvent, w.ID, note.payload(w.ID))
	return err
}

// tellTurnTx gives a turn that was just changed its new number, and says so.
func (w *sharedHeld) tellTurnTx(ctx context.Context, tx *sql.Tx, userID, turnID string) error {
	change, err := w.changeTx(ctx, tx)
	if err != nil {
		return err
	}
	note := sharedNote{TurnID: turnID, Change: change}
	if err := tx.QueryRowContext(ctx, `UPDATE space_shared_turns SET change=$2 WHERE id=$1 RETURNING chat_id,state,stop_asked AND state='running'`,
		turnID, change).Scan(&note.ChatID, &note.State, &note.Stop); err != nil {
		return err
	}
	return w.tellTx(ctx, tx, userID, note)
}

// readyTx is the computer somebody takes turns with here, or ErrSharedNotReady before every step is done.
func (w *sharedHeld) readyTx(ctx context.Context, tx *sql.Tx, userID string) (string, error) {
	var deviceID string
	err := tx.QueryRowContext(ctx, `SELECT m.device_id FROM space_shared_members m JOIN space_shared_workspaces w ON w.id=m.workspace_id
		LEFT JOIN account_devices d ON d.user_id=m.user_id AND d.device_id=m.device_id
		WHERE m.workspace_id=$1 AND m.user_id=$2 AND w.archived_at IS NULL AND `+sharedReadySQL, w.ID, userID).Scan(&deviceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSharedNotReady
	}
	return deviceID, err
}

// joinedTx holds for everyone in a workspace, also while they still set up their computer for it.
func (w *sharedHeld) joinedTx(ctx context.Context, tx *sql.Tx, userID string) error {
	joined, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_members m JOIN space_shared_workspaces w ON w.id=m.workspace_id
		WHERE m.workspace_id=$1 AND m.user_id=$2 AND w.archived_at IS NULL`, w.ID, userID)
	if err == nil && joined == 0 {
		return ErrSharedNotReady
	}
	return err
}

// endTurnTx ends a turn that the queue itself gives up on.
func (w *sharedHeld) endTurnTx(ctx context.Context, tx *sql.Tx, turnID, state, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET state=$2,reason=$3,claimed_until=NULL,finished_at=now() WHERE id=$1`,
		turnID, state, reason); err != nil {
		return err
	}
	return w.tellTurnTx(ctx, tx, "", turnID)
}

func (w *sharedHeld) stopTx(ctx context.Context, tx *sql.Tx, turnID, reason string) error {
	w.State = "stopped"
	_, err := tx.ExecContext(ctx, `UPDATE space_shared_workspaces SET state='stopped',stop_reason=$2,stopped_by_turn=$3 WHERE id=$1`, w.ID, reason, turnID)
	return err
}

// tendTx moves the queue on: a turn whose computer went silent has failed, and one that can't run is skipped. It gives
// back the turn that is next, or an empty id while one runs or nothing can.
func (w *sharedHeld) tendTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var running string
	var lost bool
	err := tx.QueryRowContext(ctx, `SELECT id,claimed_until<now() FROM space_shared_turns WHERE workspace_id=$1 AND state='running'`, w.ID).Scan(&running, &lost)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if running != "" {
		if !lost {
			return "", nil
		}
		// What it did is on that computer and nowhere else, so nobody goes on from an older state without knowing.
		if err := w.stopTx(ctx, tx, running, "lost"); err != nil {
			return "", err
		}
		return "", w.endTurnTx(ctx, tx, running, "failed", "lost")
	}
	if w.State != "active" || w.Archived {
		return "", nil
	}
	for {
		var first string
		var joined, sameDevice, ready, online bool
		var waited, away sql.NullFloat64
		err := tx.QueryRowContext(ctx, `SELECT t.id,m.user_id IS NOT NULL,COALESCE(m.device_id=t.device_id AND d.revoked_at IS NULL AND d.device_id IS NOT NULL,false),
			COALESCE(`+sharedReadySQL+`,false),COALESCE(`+sharedOnlineSQL+`,false),
			EXTRACT(epoch FROM now()-t.first_since),EXTRACT(epoch FROM now()-t.away_since)
			FROM space_shared_turns t JOIN space_shared_workspaces w ON w.id=t.workspace_id
			LEFT JOIN space_shared_members m ON m.workspace_id=t.workspace_id AND m.user_id=t.user_id
			LEFT JOIN account_devices d ON d.user_id=m.user_id AND d.device_id=m.device_id
			WHERE t.workspace_id=$1 AND t.state='queued' ORDER BY t.position,t.id LIMIT 1`, w.ID).Scan(&first, &joined, &sameDevice, &ready, &online, &waited, &away)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		reason := ""
		switch {
		case !joined:
			reason = "left"
		case !sameDevice:
			reason = "computer_offline"
		case !ready:
			reason = "not_ready"
		case !online && away.Valid && away.Float64 >= SharedAway.Seconds():
			reason = "offline"
		case online && waited.Valid && waited.Float64 >= sharedSilent.Seconds():
			reason = "checkout_missing"
		}
		if reason == "" {
			_, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET first_since=COALESCE(first_since,now()),
				away_since=CASE WHEN $2 THEN NULL ELSE COALESCE(away_since,now()) END WHERE id=$1`, first, online)
			return first, err
		}
		if err := w.endTurnTx(ctx, tx, first, "skipped", reason); err != nil {
			return "", err
		}
	}
}

// TendSharedWorkspaces moves every queue on that has something in it, also when no computer asks.
func (db *Database) TendSharedWorkspaces(ctx context.Context) error {
	waiting := [][2]string{}
	if err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var one [2]string
			err := rows.Scan(&one[0], &one[1])
			waiting = append(waiting, one)
			return err
		}, `SELECT DISTINCT w.space_id,w.id FROM space_shared_workspaces w JOIN space_shared_turns t ON t.workspace_id=w.id
			WHERE (t.state='running' AND t.claimed_until<now()) OR (t.state='queued' AND w.state='active' AND w.archived_at IS NULL)`)
	}); err != nil {
		return err
	}
	var errs []error
	for _, one := range waiting {
		errs = append(errs, db.serviceTx(ctx, func(tx *sql.Tx) error {
			held, err := holdSharedTx(ctx, tx, one[0], one[1])
			if errors.Is(err, ErrSpaceNotFound) {
				return nil
			}
			if err == nil {
				_, err = held.tendTx(ctx, tx)
			}
			return err
		}))
	}
	return errors.Join(errs...)
}

// AskShared puts a message at the end of the queue. It runs on its sender's own computer.
func (db *Database) AskShared(ctx context.Context, userID, spaceID, workspaceID, id, chatID, text string) (*SharedTurn, error) {
	if !sharedIDPattern.MatchString(id) || strings.TrimSpace(text) == "" || len(text) > maxSharedMessage || strings.ContainsRune(text, 0) {
		return nil, ErrSpaceInvalid
	}
	var out SharedTurn
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		known, err := scanSharedTurn(tx.QueryRowContext(ctx, sharedTurnSQL+` WHERE t.id=$1 AND t.workspace_id=$2 AND t.user_id=$3`, id, w.ID, userID))
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			out = known
			return err
		}
		deviceID, err := w.readyTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if waiting, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_turns WHERE workspace_id=$1 AND state='queued'`, w.ID); err != nil {
			return err
		} else if waiting >= maxSharedQueue {
			return ErrSharedQueueFull
		}
		if chats, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_chats WHERE id=$1 AND workspace_id=$2`, chatID, w.ID); err != nil {
			return err
		} else if chats == 0 {
			return ErrSpaceNotFound
		}
		if err := insertedTx(ctx, tx, `INSERT INTO space_shared_turns(id,workspace_id,chat_id,user_id,device_id,engine_id,body,position)
			SELECT $1,$2,$3,$4,$5,$6,$7,COALESCE(max(position),0)+1 FROM space_shared_turns WHERE workspace_id=$2 ON CONFLICT DO NOTHING`,
			id, w.ID, chatID, userID, deviceID, w.EngineID, text); err != nil {
			return err
		}
		if err := w.tellTurnTx(ctx, tx, userID, id); err != nil {
			return err
		}
		out, err = scanSharedTurn(tx.QueryRowContext(ctx, sharedTurnSQL+` WHERE t.id=$1`, id))
		return err
	})
	return &out, err
}

// OrderSharedQueue puts what waits in a new order. A message sent meanwhile keeps its place at the end.
func (db *Database) OrderSharedQueue(ctx context.Context, userID, spaceID, workspaceID string, turnIDs []string) error {
	return db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.joinedTx(ctx, tx, userID); err != nil {
			return err
		}
		waiting, err := idsTx(ctx, tx, `SELECT id FROM space_shared_turns WHERE workspace_id=$1 AND state='queued' ORDER BY position,id`, w.ID)
		if err != nil || len(waiting) == 0 {
			return err
		}
		order := []string{}
		for _, id := range append(slices.Clone(turnIDs), waiting...) {
			if slices.Contains(waiting, id) && !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns t SET position=n.first+o.at-1,first_since=NULL,away_since=NULL
			FROM unnest($2::text[]) WITH ORDINALITY AS o(id,at),
				(SELECT min(position) AS first FROM space_shared_turns WHERE workspace_id=$1 AND state='queued') n
			WHERE t.id=o.id`, w.ID, pq.Array(order)); err != nil {
			return err
		}
		return w.tellTx(ctx, tx, userID, sharedNote{})
	})
}

// CancelShared takes a message out of the queue, or asks the computer that runs it to stop. That one still saves what it did.
func (db *Database) CancelShared(ctx context.Context, userID, spaceID, workspaceID, turnID string) error {
	return db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var state, sender string
		err := tx.QueryRowContext(ctx, `SELECT state,COALESCE(user_id,'') FROM space_shared_turns WHERE id=$1 AND workspace_id=$2`, turnID, w.ID).Scan(&state, &sender)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if sender != userID {
			if err := w.joinedTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		switch state {
		case "queued":
			_, err = tx.ExecContext(ctx, `UPDATE space_shared_turns SET state='canceled',canceled_by=$2,finished_at=now() WHERE id=$1`, turnID, userID)
		case "running":
			_, err = tx.ExecContext(ctx, `UPDATE space_shared_turns SET stop_asked=true,canceled_by=COALESCE(canceled_by,$2) WHERE id=$1`, turnID, userID)
		default:
			return nil
		}
		if err != nil {
			return err
		}
		return w.tellTurnTx(ctx, tx, userID, turnID)
	})
}
