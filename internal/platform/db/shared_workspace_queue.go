package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	// SharedClaim is how long a computer keeps its turn without a word.
	SharedClaim = 60 * time.Second
	// SharedAway is how long the queue waits for a computer that went offline.
	SharedAway = 20 * time.Second
	// sharedSilent is how long it waits for one that is online and doesn't take its turn.
	sharedSilent = 90 * time.Second

	maxSharedQueue           = 100
	maxSharedMessage         = 100_000
	maxSharedDocument        = 512 << 10
	maxSharedTurnAttachments = 10
)

// sharedStops are the ways a turn can end that leave the project in a state somebody has to look at.
var sharedStops = []string{"pull_failed", "push_failed", "secret_found"}

// SharedTurnAttachment is metadata for an uploaded Space attachment linked to a shared turn.
type SharedTurnAttachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MIME string `json:"mime"`
	Size int64  `json:"size"`
}

// SharedAskInput is a new message queued in a shared workspace chat.
type SharedAskInput struct {
	ID            string   `json:"id"`
	ChatID        string   `json:"chat_id"`
	Text          string   `json:"text"`
	EngineID      string   `json:"engine_id"`
	AttachmentIDs []string `json:"attachment_ids,omitempty"`
	ReplyToTurnID string   `json:"reply_to_turn_id,omitempty"`
}

type SharedTurn struct {
	ID              string                 `json:"id"`
	ChatID          string                 `json:"chat_id"`
	UserID          string                 `json:"user_id"`
	DeviceID        string                 `json:"device_id"`
	EngineID        string                 `json:"engine_id"`
	Text            string                 `json:"text"`
	Attachments     []SharedTurnAttachment `json:"attachments,omitempty"`
	ReplyToTurnID   string                 `json:"reply_to_turn_id,omitempty"`
	State           string                 `json:"state"`
	Reason          string                 `json:"reason"`
	CanceledBy      string                 `json:"canceled_by"`
	Position        int64                  `json:"position"`
	Document        json.RawMessage        `json:"document"`
	QuestionAnswers []SharedQuestionAnswer `json:"question_answers,omitempty"`
	Commit          string                 `json:"commit"`
	Change          int64                  `json:"change"`
	CreatedAt       time.Time              `json:"created_at"`
	StartedAt       *time.Time             `json:"started_at,omitempty"`
	FinishedAt      *time.Time             `json:"finished_at,omitempty"`
}

const sharedTurnSQL = `SELECT t.id,t.chat_id,COALESCE(t.user_id,''),t.device_id,t.engine_id,t.body,t.attachments,COALESCE(t.reply_to_turn_id,''),t.state,t.reason,COALESCE(t.canceled_by,''),t.position,
	t.document,
	COALESCE((SELECT jsonb_agg(jsonb_build_object(
		'request_id',a.request_id,
		'answered_by_user_id',COALESCE(a.answered_by_user_id,''),
		'answered_by_name',COALESCE(u.username,''),
		'answer',a.answer,
		'delivered_at',a.delivered_at,
		'created_at',a.created_at
	) ORDER BY a.created_at,a.request_id)
	FROM space_shared_turn_question_answers a
	LEFT JOIN users u ON u.id=a.answered_by_user_id
	WHERE a.turn_id=t.id),'[]'::jsonb),
	t.commit_id,t.change,t.created_at,t.started_at,t.finished_at FROM space_shared_turns t`

func scanSharedTurn(row interface{ Scan(...any) error }) (SharedTurn, error) {
	var out SharedTurn
	var attachments, document, questionAnswers []byte
	err := row.Scan(&out.ID, &out.ChatID, &out.UserID, &out.DeviceID, &out.EngineID, &out.Text, &attachments, &out.ReplyToTurnID, &out.State, &out.Reason, &out.CanceledBy, &out.Position,
		&document, &questionAnswers, &out.Commit, &out.Change, &out.CreatedAt, &out.StartedAt, &out.FinishedAt)
	if err != nil {
		return out, err
	}
	if len(attachments) > 0 && string(attachments) != "[]" && string(attachments) != "null" {
		if unmarshalErr := json.Unmarshal(attachments, &out.Attachments); unmarshalErr != nil {
			return out, unmarshalErr
		}
	}
	if len(questionAnswers) > 0 && string(questionAnswers) != "[]" && string(questionAnswers) != "null" {
		if unmarshalErr := json.Unmarshal(questionAnswers, &out.QuestionAnswers); unmarshalErr != nil {
			return out, unmarshalErr
		}
	}
	if out.Document = json.RawMessage(document); len(document) == 0 {
		out.Document = json.RawMessage("null")
	}
	return out, nil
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
	AccessScope  string
	OwnerTeamID  string
	State        string
	Archived     bool
}

type sharedNote struct {
	ChatID           string
	TurnID           string
	Change           int64
	State            string
	Stop             bool
	QuestionAnswer   bool
	RequestID        string
	AnsweredByUserID string
}

func (n sharedNote) payload(workspaceID string) map[string]any {
	payload := map[string]any{"workspace_id": workspaceID, "change": n.Change}
	if n.TurnID != "" {
		payload["chat_id"], payload["turn_id"], payload["state"], payload["stop"] = n.ChatID, n.TurnID, n.State, n.Stop
	} else if n.ChatID != "" {
		payload["chat_id"] = n.ChatID
	}
	if n.QuestionAnswer {
		payload["question_answer"] = true
		if n.RequestID != "" {
			payload["request_id"] = n.RequestID
		}
		if n.AnsweredByUserID != "" {
			payload["answered_by_user_id"] = n.AnsweredByUserID
		}
	}
	return payload
}

func holdSharedTx(ctx context.Context, tx *sql.Tx, spaceID, id string) (*sharedHeld, error) {
	w := &sharedHeld{ID: id, SpaceID: spaceID}
	err := tx.QueryRowContext(ctx, `SELECT setup_version,engine_id,COALESCE(created_by,''),access_scope,COALESCE(owner_team_id,''),state,archived_at IS NOT NULL FROM space_shared_workspaces
		WHERE id=$1 AND space_id=$2 FOR UPDATE`, id, spaceID).Scan(&w.SetupVersion, &w.EngineID, &w.CreatedBy, &w.AccessScope, &w.OwnerTeamID, &w.State, &w.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return w, err
}

// inShared runs one change to a shared workspace, for somebody who has access to it.
func (db *Database) inShared(ctx context.Context, userID, spaceID, id string, change func(*sql.Tx, *sharedHeld) error) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSharedWorkspaceAccessTx(ctx, tx, spaceID, id, userID); err != nil {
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

// sharedLeftSQL holds for a turn t of someone who may not be in the workspace anymore.
const sharedLeftSQL = `(t.user_id IS NULL OR NOT permit_sees(t.user_id,'workspace',t.workspace_id) AND NOT misty_run_hides('workspace',t.workspace_id,t.user_id))`

// tendTx moves the queue on: a turn whose computer went silent or whose sender was taken out has failed, and one that
// can't run is skipped. It gives back the turn that is next, or an empty id while one runs or nothing can.
func (w *sharedHeld) tendTx(ctx context.Context, tx *sql.Tx) (string, error) {
	var running string
	var lost, left bool
	err := tx.QueryRowContext(ctx, `SELECT t.id,t.claimed_until<now(),`+sharedLeftSQL+` FROM space_shared_turns t
		WHERE t.workspace_id=$1 AND t.state='running'`, w.ID).Scan(&running, &lost, &left)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if left {
		// The others go on without it: nobody else can get at what it did on that computer.
		if err := w.endTurnTx(ctx, tx, running, "failed", "left"); err != nil {
			return "", err
		}
		running = ""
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
		err := tx.QueryRowContext(ctx, `SELECT t.id,(m.user_id IS NOT NULL AND permit_sees(m.user_id,'workspace',w.id)),COALESCE(m.device_id=t.device_id AND d.revoked_at IS NULL AND d.device_id IS NOT NULL,false),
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
