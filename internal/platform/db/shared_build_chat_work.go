package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	// AccountTopicSharedBuildChatHere tells the people of a shared chat that someone came, left or is typing.
	AccountTopicSharedBuildChatHere = "shared_build_chat_here"
	// AccountTopicSharedBuildChatWork tells only the owner's computers that someone did something in a chat of theirs.
	AccountTopicSharedBuildChatWork = "shared_build_chat_work"

	SharedBuildChatRead = "read"
	SharedBuildChatWork = "work"

	sharedBuildChatHereFor         = 45 * time.Second
	sharedBuildChatTypingFor       = 8 * time.Second
	maxSharedBuildChatWaiting      = 50
	maxSharedBuildChatActionsShown = 200
	maxSharedBuildChatText         = 32 << 10
)

var (
	// ErrSharedBuildChatReadOnly refuses someone who may only read, or anyone once the chat left its own computer.
	ErrSharedBuildChatReadOnly = errors.New("this person can only read the chat")
	// ErrSharedBuildChatNoMachine refuses letting people work in a chat that has no computer of its own.
	ErrSharedBuildChatNoMachine = errors.New("the chat has no computer of its own")
	// ErrSharedBuildChatAnswered refuses an answer that came after the first one.
	ErrSharedBuildChatAnswered = errors.New("the question was already answered")
	// ErrSharedBuildChatBusy refuses more while too much already waits.
	ErrSharedBuildChatBusy = errors.New("too much already waits in this chat")

	sharedBuildActionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
)

// SharedBuildChatPerson is one chosen person and what the owner lets them do.
type SharedBuildChatPerson struct {
	UserID string `json:"user_id"`
	Level  string `json:"level"`
}

// SharedBuildChatAction is something a person did in a chat that isn't theirs, and what came of it.
type SharedBuildChatAction struct {
	ID        string          `json:"id"`
	SessionID string          `json:"session_id"`
	UserID    string          `json:"user_id"`
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	RequestID string          `json:"request_id,omitempty"`
	Body      json.RawMessage `json:"body"`
	State     string          `json:"state"`
	Reason    string          `json:"reason,omitempty"`
	TurnID    string          `json:"turn_id,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// SharedBuildChatPresence is one person of the chat, its owner included.
type SharedBuildChatPresence struct {
	SharedBuildChatViewer
	Level  string `json:"level"`
	Here   bool   `json:"here"`
	Typing bool   `json:"typing"`
}

// SharedBuildChatTogether is what everyone in a shared chat sees besides its turns.
type SharedBuildChatTogether struct {
	SessionID string                    `json:"session_id"`
	SpaceID   string                    `json:"space_id"`
	OwnerID   string                    `json:"owner_user_id"`
	Level     string                    `json:"level"`
	InMachine bool                      `json:"in_machine"`
	People    []SharedBuildChatPresence `json:"people"`
	Actions   []SharedBuildChatAction   `json:"actions"`
	Live      json.RawMessage           `json:"live"`
}

// sharedBuildChatPlace is where a chat runs and who asks about it.
type sharedBuildChatPlace struct {
	SpaceID, OwnerID, HostDeviceID, Level string
	InMachine                             bool
}

// sharedBuildChatForTx reads the chat for one of its people. The owner's level is "owner". Anyone else gets the same
// answer as for a chat that isn't there. It locks the chat, so a change of who may work in it comes before or after.
func sharedBuildChatForTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) (sharedBuildChatPlace, error) {
	var place sharedBuildChatPlace
	err := tx.QueryRowContext(ctx, `
		SELECT c.space_id, c.owner_user_id, c.host_device_id, c.in_machine,
		       CASE WHEN c.owner_user_id = $2 THEN 'owner' ELSE COALESCE((
		           SELECT v.level FROM shared_build_chat_viewers v
		           JOIN space_members sm ON sm.space_id = v.space_id AND sm.user_id = v.user_id
		           WHERE v.session_id = c.session_id AND v.space_id = c.space_id AND v.user_id = $2), '') END
		FROM shared_build_chats c
		JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
		JOIN space_members owner_m ON owner_m.space_id = c.space_id AND owner_m.user_id = c.owner_user_id
		JOIN owner_agent_sessions oas ON oas.id = c.session_id AND oas.owner_user_id = c.owner_user_id AND oas.archived_at IS NULL
		JOIN users owner_u ON owner_u.id = c.owner_user_id AND owner_u.lifecycle_state = 'active'
		WHERE c.session_id = $1
		FOR UPDATE OF c
	`, sessionID, userID).Scan(&place.SpaceID, &place.OwnerID, &place.HostDeviceID, &place.InMachine, &place.Level)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && place.Level == "") {
		return place, ErrSharedBuildChatNotFound
	}
	return place, err
}

func validSharedBuildChatID(sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return "", ErrSharedBuildChatInvalid
	}
	return sessionID, nil
}

// SharedBuildChatTogether answers with who is here, who did what and what waits, for the owner or a chosen person.
func (db *Database) SharedBuildChatTogether(ctx context.Context, userID, sessionID string) (*SharedBuildChatTogether, error) {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return nil, err
	}
	out := &SharedBuildChatTogether{SessionID: sessionID, People: []SharedBuildChatPresence{}, Actions: []SharedBuildChatAction{}}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		out.SpaceID, out.OwnerID, out.Level, out.InMachine = place.SpaceID, place.OwnerID, place.Level, place.InMachine
		var live []byte
		if err := tx.QueryRowContext(ctx, `SELECT live FROM shared_build_chats WHERE session_id = $1`, sessionID).Scan(&live); err != nil {
			return err
		}
		out.Live = SanitizeSharedBuildTurnDocument(live)
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var person SharedBuildChatPresence
			if err := rows.Scan(&person.UserID, &person.Username, &person.AvatarVersion, &person.Level, &person.Here, &person.Typing); err != nil {
				return err
			}
			person.Name = person.Username
			out.People = append(out.People, person)
			return nil
		}, `
			SELECT u.id, u.username, u.avatar_version, 'owner', EXISTS(
			           SELECT 1 FROM device_presence p WHERE p.user_id = u.id AND p.role <> 'host'), false
			FROM users u WHERE u.id = $2
			UNION ALL
			(SELECT u.id, u.username, u.avatar_version, v.level,
			       COALESCE(v.here_at > now() - make_interval(secs => $3), false),
			       COALESCE(v.typing_until > now(), false)
			FROM shared_build_chat_viewers v
			JOIN space_members sm ON sm.space_id = v.space_id AND sm.user_id = v.user_id
			JOIN users u ON u.id = v.user_id AND u.lifecycle_state = 'active'
			WHERE v.session_id = $1 ORDER BY u.username, u.id)
		`, sessionID, place.OwnerID, sharedBuildChatHereFor.Seconds()); err != nil {
			return err
		}
		out.Actions, err = sharedBuildChatActionsTx(ctx, tx, `WHERE a.session_id = $1 ORDER BY a.created_at DESC LIMIT $2`,
			sessionID, maxSharedBuildChatActionsShown)
		slices.Reverse(out.Actions)
		return err
	})
	if err != nil {
		return nil, err
	}
	if out.Level != "owner" {
		// Someone else's words are cleaned like the turns are.
		for i := range out.Actions {
			if out.Actions[i].UserID != userID {
				out.Actions[i].Body = SanitizeSharedBuildTurnDocument(out.Actions[i].Body)
			}
		}
	}
	return out, nil
}

func sharedBuildChatActionsTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]SharedBuildChatAction, error) {
	actions := []SharedBuildChatAction{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var action SharedBuildChatAction
		var body []byte
		if err := rows.Scan(&action.ID, &action.SessionID, &action.UserID, &action.Name, &action.Kind, &action.RequestID, &body,
			&action.State, &action.Reason, &action.TurnID, &action.CreatedAt); err != nil {
			return err
		}
		action.Body = body
		actions = append(actions, action)
		return nil
	}, `SELECT a.id, a.session_id, a.user_id, u.username, a.kind, a.request_id, a.body, a.state, a.reason, a.turn_id, a.created_at
		FROM shared_build_chat_actions a JOIN users u ON u.id = a.user_id `+where, args...)
	return actions, err
}

// cleanSharedBuildAction keeps only what each kind of action needs, so nothing else reaches the owner's computer.
func cleanSharedBuildAction(kind string, body json.RawMessage) (json.RawMessage, error) {
	var given struct {
		Text     string          `json:"text"`
		Answer   json.RawMessage `json:"answer"`
		ActionID string          `json:"action_id"`
	}
	if len(body) > 0 && json.Unmarshal(body, &given) != nil {
		return nil, ErrSharedBuildChatInvalid
	}
	text := strings.TrimSpace(strings.ReplaceAll(given.Text, "\x00", ""))
	kept := map[string]any{}
	switch kind {
	case "message", "steer":
		if text == "" || len(text) > maxSharedBuildChatText {
			return nil, ErrSharedBuildChatInvalid
		}
		kept["text"] = text
	case "answer":
		var answer map[string]any
		if json.Unmarshal(given.Answer, &answer) != nil || len(answer) == 0 || len(given.Answer) > maxSharedBuildChatText {
			return nil, ErrSharedBuildChatInvalid
		}
		kept["answer"] = answer
	case "unqueue":
		if !sharedBuildActionIDPattern.MatchString(given.ActionID) {
			return nil, ErrSharedBuildChatInvalid
		}
		kept["action_id"] = given.ActionID
	case "stop":
	default:
		return nil, ErrSharedBuildChatInvalid
	}
	return json.Marshal(kept)
}

// ActInSharedBuildChat writes down what a person did, for the owner's computer to take. The same ID counts once. Only
// someone who may work in the chat can, and only while it runs on its own computer. That computer checks both again.
func (db *Database) ActInSharedBuildChat(ctx context.Context, userID, sessionID string, action SharedBuildChatAction) (*SharedBuildChatAction, error) {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return nil, err
	}
	action.RequestID = strings.TrimSpace(action.RequestID)
	if !sharedBuildActionIDPattern.MatchString(action.ID) || len(action.RequestID) > 128 ||
		(action.Kind == "answer") != (action.RequestID != "") {
		return nil, ErrSharedBuildChatInvalid
	}
	body, err := cleanSharedBuildAction(action.Kind, action.Body)
	if err != nil {
		return nil, err
	}
	var out *SharedBuildChatAction
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		if place.Level != SharedBuildChatWork || !place.InMachine {
			return ErrSharedBuildChatReadOnly
		}
		known, err := sharedBuildChatActionsTx(ctx, tx, `WHERE a.session_id = $1 AND a.id = $2`, sessionID, action.ID)
		if err != nil {
			return err
		}
		if len(known) == 1 {
			if known[0].UserID != userID {
				return ErrSharedBuildChatInvalid
			}
			out = &known[0]
			return nil
		}
		var waiting int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM shared_build_chat_actions WHERE session_id = $1 AND state = 'waiting'`,
			sessionID).Scan(&waiting); err != nil {
			return err
		}
		// Stopping and answering always get through, because they make the line shorter.
		if waiting >= maxSharedBuildChatWaiting && (action.Kind == "message" || action.Kind == "steer") {
			return ErrSharedBuildChatBusy
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO shared_build_chat_actions (id, session_id, user_id, kind, request_id, body)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, action.ID, sessionID, userID, action.Kind, action.RequestID, string(body)); err != nil {
			var failed *pq.Error
			if errors.As(err, &failed) && failed.Constraint == "shared_build_chat_actions_first_answer_idx" {
				return ErrSharedBuildChatAnswered
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chat_viewers SET here_at = now(), typing_until = NULL WHERE session_id = $1 AND user_id = $2`,
			sessionID, userID); err != nil {
			return err
		}
		saved, err := sharedBuildChatActionsTx(ctx, tx, `WHERE a.session_id = $1 AND a.id = $2`, sessionID, action.ID)
		if err != nil {
			return err
		}
		out = &saved[0]
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: place.OwnerID, Topic: AccountTopicSharedBuildChatWork, ID: sessionID}); err != nil {
			return err
		}
		return tellSharedBuildChatTx(ctx, tx, AccountTopicSharedBuildChatHere, sessionID, place.OwnerID)
	})
	return out, err
}

// tellSharedBuildChatTx tells everyone in the chat, its owner included, and nobody else in the Space.
func tellSharedBuildChatTx(ctx context.Context, tx *sql.Tx, topic, sessionID, ownerID string) error {
	people, err := sharedBuildChatViewerIDsTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	for _, person := range append(people, ownerID) {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: person, Topic: topic, ID: sessionID}); err != nil {
			return err
		}
	}
	return nil
}
