package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// SharedLive is news about a running turn that is worth telling and not worth keeping: the next one replaces it.
type SharedLive struct {
	Event   SpaceEvent
	UserIDs []string
}

// SharedWord is what a running turn's computer hears back.
type SharedWord struct {
	Stop           bool                   `json:"stop"`
	PendingAnswers []SharedQuestionAnswer `json:"pending_answers,omitempty"`
}

// NextShared hands a computer its turn when it is that computer's, and nothing otherwise.
func (db *Database) NextShared(ctx context.Context, userID, spaceID, workspaceID, deviceID string) (*SharedTurn, error) {
	var out *SharedTurn
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		first, err := w.tendTx(ctx, tx)
		if err != nil || first == "" {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET state='running',started_at=now(),claimed_until=now()+$4*interval '1 second',
			away_since=NULL WHERE id=$1 AND user_id=$2 AND device_id=$3 AND state='queued'`, first, userID, deviceID, SharedClaim.Seconds())
		if err != nil {
			return err
		}
		if taken, err := result.RowsAffected(); err != nil || taken == 0 {
			return err
		}
		if err := w.tellTurnTx(ctx, tx, userID, first); err != nil {
			return err
		}
		turn, err := scanSharedTurn(tx.QueryRowContext(ctx, sharedTurnSQL+` WHERE t.id=$1`, first))
		out = &turn
		return err
	})
	return out, err
}

// ownTurnTx renews the claim of the computer that runs a turn. Any other one hears that it is over.
func (w *sharedHeld) ownTurnTx(ctx context.Context, tx *sql.Tx, userID, deviceID, turnID string) (stop bool, err error) {
	err = tx.QueryRowContext(ctx, `UPDATE space_shared_turns SET claimed_until=now()+$5*interval '1 second'
		WHERE id=$1 AND workspace_id=$2 AND user_id=$3 AND device_id=$4 AND state='running' AND claimed_until>=now() RETURNING stop_asked`,
		turnID, w.ID, userID, deviceID, SharedClaim.Seconds()).Scan(&stop)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSharedTurnOver
	}
	return stop, err
}

func (db *Database) KeepSharedTurn(ctx context.Context, userID, spaceID, workspaceID, deviceID, turnID string, deliveredRequestIDs ...string) (word SharedWord, err error) {
	err = db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) (err error) {
		word.Stop, err = w.ownTurnTx(ctx, tx, userID, deviceID, turnID)
		if err != nil {
			return err
		}
		if err := markDeliveredQuestionAnswersTx(ctx, tx, w.ID, turnID, deliveredRequestIDs); err != nil {
			return err
		}
		word.PendingAnswers, err = pendingQuestionAnswersTx(ctx, tx, w.ID, turnID)
		return err
	})
	return word, err
}

// ShowSharedTurn saves how far a running turn is, and says who to tell. Its news isn't kept: there is one every second.
func (db *Database) ShowSharedTurn(ctx context.Context, userID, spaceID, workspaceID, deviceID, turnID string, document json.RawMessage, sent int64, deliveredRequestIDs ...string) (SharedWord, *SharedLive, error) {
	var word SharedWord
	var live *SharedLive
	if !validSharedDocument(document) {
		return word, nil, ErrSpaceInvalid
	}
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var err error
		if word.Stop, err = w.ownTurnTx(ctx, tx, userID, deviceID, turnID); err != nil {
			return err
		}
		if err := markDeliveredQuestionAnswersTx(ctx, tx, w.ID, turnID, deliveredRequestIDs); err != nil {
			return err
		}
		if word.PendingAnswers, err = pendingQuestionAnswersTx(ctx, tx, w.ID, turnID); err != nil {
			return err
		}
		change, err := w.changeTx(ctx, tx)
		if err != nil {
			return err
		}
		note := sharedNote{TurnID: turnID, Change: change, State: "running", Stop: word.Stop}
		err = tx.QueryRowContext(ctx, `UPDATE space_shared_turns SET document=COALESCE($2::json,document),sent=$3,change=$4 WHERE id=$1 AND ($3=0 OR sent<$3)
			RETURNING chat_id`, turnID, documentOrNull(document), sent, change).Scan(&note.ChatID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		event := SpaceEvent{SpaceID: spaceID, EventType: SharedWorkspaceEvent, ActorUserID: userID, EntityID: w.ID}
		if event.Payload, err = json.Marshal(note.payload(w.ID)); err != nil {
			return err
		}
		// It takes a number of its own, because an app hears each number once.
		if err := tx.QueryRowContext(ctx, `SELECT nextval('space_events_id_seq'),now()`).Scan(&event.ID, &event.CreatedAt); err != nil {
			return err
		}
		live = &SharedLive{Event: event}
		live.UserIDs, err = idsTx(ctx, tx, `SELECT user_id FROM space_members WHERE space_id=$1 AND misty_sees_shared_workspace($2,user_id)`, spaceID, w.ID)
		return err
	})
	return word, live, err
}

type SharedFinish struct {
	State    string          `json:"state"`
	Commit   string          `json:"commit"`
	Reason   string          `json:"reason"`
	Document json.RawMessage `json:"document"`
}

func (db *Database) FinishSharedTurn(ctx context.Context, userID, spaceID, workspaceID, deviceID, turnID string, in SharedFinish) error {
	in.Reason = strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(in.Reason, "\x00", ""), ""))
	if runes := []rune(in.Reason); len(runes) > 1000 {
		in.Reason = string(runes[:1000])
	}
	if !slices.Contains([]string{"done", "failed", "canceled"}, in.State) || len(in.Commit) > 64 || !validSharedDocument(in.Document) {
		return ErrSpaceInvalid
	}
	return db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if _, err := w.ownTurnTx(ctx, tx, userID, deviceID, turnID); err != nil {
			// The answer to the first try may have been lost on the way.
			var same bool
			again := tx.QueryRowContext(ctx, `SELECT state=$4 AND commit_id=$5 AND reason=$6 FROM space_shared_turns
				WHERE id=$1 AND workspace_id=$2 AND user_id=$3`, turnID, w.ID, userID, in.State, in.Commit, in.Reason).Scan(&same)
			if errors.Is(err, ErrSharedTurnOver) && again == nil && same {
				return nil
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET state=$2,commit_id=$3,reason=$4,document=COALESCE($5::json,document),
			claimed_until=NULL,finished_at=now() WHERE id=$1`, turnID, in.State, in.Commit, in.Reason, documentOrNull(in.Document)); err != nil {
			return err
		}
		code, _, _ := strings.Cut(in.Reason, ":")
		code = strings.TrimSpace(code)
		if slices.Contains(sharedStops, code) {
			if err := w.stopTx(ctx, tx, turnID, in.Reason); err != nil {
				return err
			}
		}
		// The computer found out that a step of joining isn't done anymore. Only its own person has to do it again.
		undone := map[string]string{"setup_changed": "setup_version=0", "agent_missing": "agent_ready=false", "checkout_missing": "project_ready=false"}[code]
		if undone != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_shared_members SET `+undone+` WHERE workspace_id=$1 AND user_id=$2`, w.ID, userID); err != nil {
				return err
			}
		}
		return w.tellTurnTx(ctx, tx, userID, turnID)
	})
}

func (db *Database) SharedChats(ctx context.Context, userID, spaceID, workspaceID string) ([]SharedChat, error) {
	out := []SharedChat{}
	err := db.readShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var chat SharedChat
			err := rows.Scan(&chat.ID, &chat.Title, &chat.CreatedBy, &chat.CreatedAt)
			out = append(out, chat)
			return err
		}, `SELECT id,title,COALESCE(created_by,''),created_at FROM space_shared_chats WHERE workspace_id=$1 ORDER BY created_at,id`, workspaceID)
	})
	return out, err
}

func (db *Database) StartSharedChat(ctx context.Context, userID, spaceID, workspaceID, id, title string) (*SharedChat, error) {
	if !sharedIDPattern.MatchString(id) || strings.ContainsRune(title, 0) {
		return nil, ErrSpaceInvalid
	}
	out := &SharedChat{}
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		read := func() error {
			return tx.QueryRowContext(ctx, `SELECT id,title,COALESCE(created_by,''),created_at FROM space_shared_chats
				WHERE id=$1 AND workspace_id=$2 AND created_by=$3`, id, w.ID, userID).Scan(&out.ID, &out.Title, &out.CreatedBy, &out.CreatedAt)
		}
		if err := read(); !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := w.readyTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := insertedTx(ctx, tx, `INSERT INTO space_shared_chats(id,workspace_id,title,created_by) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			id, w.ID, sharedTitle(title), userID); err != nil {
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{ChatID: id}); err != nil {
			return err
		}
		return read()
	})
	return out, err
}

func (db *Database) readShared(ctx context.Context, userID, spaceID, workspaceID string, read func(*sql.Tx) error) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSharedWorkspaceAccessTx(ctx, tx, spaceID, workspaceID, userID); err != nil {
			return err
		}
		return read(tx)
	})
}

// SharedTurns are a chat's turns, the oldest first. afterChange asks for what changed since instead, in that order.
func (db *Database) SharedTurns(ctx context.Context, userID, spaceID, workspaceID, chatID, before string, afterChange *int64, limit int) ([]SharedTurn, bool, error) {
	if limit < 1 || limit > 100 {
		limit = 30
	}
	out := []SharedTurn{}
	where, args := ` WHERE t.workspace_id=$1 AND t.chat_id=$2`, []any{workspaceID, chatID, limit + 1}
	order := ` ORDER BY t.created_at DESC,t.id DESC LIMIT $3`
	if afterChange != nil {
		where, args, order = where+` AND t.change>$4`, append(args, *afterChange), ` ORDER BY t.change LIMIT $3`
	} else if before != "" {
		where, args = where+` AND (t.created_at,t.id)<(SELECT b.created_at,b.id FROM space_shared_turns b WHERE b.id=$4 AND b.chat_id=$2)`, append(args, before)
	}
	err := db.readShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			turn, err := scanSharedTurn(rows)
			out = append(out, turn)
			return err
		}, sharedTurnSQL+where+order, args...)
	})
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	if afterChange == nil {
		slices.Reverse(out)
	}
	return out, more, err
}

// SharedQueue is what runs and what waits, in the order it runs.
func (db *Database) SharedQueue(ctx context.Context, userID, spaceID, workspaceID string) ([]SharedTurn, error) {
	out := []SharedTurn{}
	err := db.readShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			turn, err := scanSharedTurn(rows)
			out = append(out, turn)
			return err
		}, sharedTurnSQL+` WHERE t.workspace_id=$1 AND t.state IN ('running','queued') ORDER BY t.state='queued',t.position,t.id`, workspaceID)
	})
	return out, err
}
