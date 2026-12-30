package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// HereInSharedBuildChat keeps a person shown as here for a while, and as typing for a few seconds. The others only hear
// of it when something changed.
func (db *Database) HereInSharedBuildChat(ctx context.Context, userID, sessionID string, here, typing bool) error {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, userID, sessionID)
		if err != nil || place.Level == "owner" {
			return err
		}
		var wasHere, wasTyping bool
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(here_at > now() - make_interval(secs => $3), false), COALESCE(typing_until > now(), false)
			FROM shared_build_chat_viewers WHERE session_id = $1 AND user_id = $2
		`, sessionID, userID, sharedBuildChatHereFor.Seconds()).Scan(&wasHere, &wasTyping); err != nil {
			return err
		}
		typing = typing && here && place.Level == SharedBuildChatWork
		if _, err := tx.ExecContext(ctx, `
			UPDATE shared_build_chat_viewers
			SET here_at = CASE WHEN $3 THEN now() END,
			    typing_until = CASE WHEN $4 THEN now() + make_interval(secs => $5) END
			WHERE session_id = $1 AND user_id = $2
		`, sessionID, userID, here, typing, sharedBuildChatTypingFor.Seconds()); err != nil {
			return err
		}
		if wasHere == here && wasTyping == typing {
			return nil
		}
		return tellSharedBuildChatTx(ctx, tx, AccountTopicSharedBuildChatHere, sessionID, place.OwnerID)
	})
}

// SetSharedBuildChatMachine is how the computer a chat runs on says that it works on a computer of its own there, or no
// longer does. Once it doesn't, nobody but the owner works in it any more, and what still waits is refused.
func (db *Database) SetSharedBuildChatMachine(ctx context.Context, ownerID, sessionID, deviceID string, inMachine bool) error {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, ownerID, sessionID)
		if err != nil {
			return err
		}
		if place.Level != "owner" {
			return ErrSharedBuildChatNotFound
		}
		// Another of the owner's computers can't end what runs on this one.
		if !inMachine && place.HostDeviceID != "" && place.HostDeviceID != deviceID {
			return nil
		}
		if place.InMachine == inMachine && (!inMachine || place.HostDeviceID == deviceID) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE shared_build_chats SET in_machine = $2, host_device_id = $3, updated_at = now(),
			    live = CASE WHEN $2 THEN live ELSE '{}'::jsonb END
			WHERE session_id = $1
		`, sessionID, inMachine, deviceID); err != nil {
			return err
		}
		if !inMachine {
			if err := endWorkInSharedBuildChatTx(ctx, tx, sessionID, "", "The chat no longer has a computer of its own."); err != nil {
				return err
			}
		}
		return tellSharedBuildChatTx(ctx, tx, AccountTopicSharedBuildChat, sessionID, ownerID)
	})
}

// endWorkInSharedBuildChatTx leaves one person, or everyone, with reading only and refuses what of theirs still waits.
func endWorkInSharedBuildChatTx(ctx context.Context, tx *sql.Tx, sessionID, userID, reason string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chat_viewers SET level = 'read', typing_until = NULL
		WHERE session_id = $1 AND ($2 = '' OR user_id = $2)`, sessionID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE shared_build_chat_actions SET state = 'refused', reason = $3, updated_at = now()
		WHERE session_id = $1 AND ($2 = '' OR user_id = $2) AND state = 'waiting'`, sessionID, userID, reason)
	return err
}

// SetSharedBuildChatLive keeps what the owner's computer lets the others see besides the turns.
func (db *Database) SetSharedBuildChatLive(ctx context.Context, ownerID, sessionID, deviceID string, live json.RawMessage) error {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return err
	}
	var object map[string]any
	if json.Unmarshal(live, &object) != nil || object == nil {
		return ErrSharedBuildChatInvalid
	}
	clean := SanitizeSharedBuildTurnDocument(live)
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE shared_build_chats SET live = $4
			WHERE session_id = $1 AND owner_user_id = $2 AND host_device_id = $3 AND in_machine AND live IS DISTINCT FROM $4::jsonb`,
			sessionID, ownerID, deviceID, string(clean))
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			return err
		}
		return tellSharedBuildChatTx(ctx, tx, AccountTopicSharedBuildChatHere, sessionID, ownerID)
	})
}

// WaitingSharedBuildChatActions is what the owner's computer has to look at, oldest first.
func (db *Database) WaitingSharedBuildChatActions(ctx context.Context, ownerID, deviceID string) ([]SharedBuildChatAction, error) {
	var actions []SharedBuildChatAction
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		actions, err = sharedBuildChatActionsTx(ctx, tx, `
			JOIN shared_build_chats c ON c.session_id = a.session_id
			WHERE c.owner_user_id = $1 AND c.host_device_id = $2 AND c.in_machine AND a.state = 'waiting'
			ORDER BY a.created_at, a.id LIMIT 200`, ownerID, deviceID)
		return err
	})
	return actions, err
}

// FinishSharedBuildChatAction is how the owner's computer says what came of an action. What is over stays over.
func (db *Database) FinishSharedBuildChatAction(ctx context.Context, ownerID, sessionID, deviceID, actionID, state, reason, turnID string) error {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"taken", "done", "refused"}, state) || !sharedBuildActionIDPattern.MatchString(actionID) || len(turnID) > 128 {
		return ErrSharedBuildChatInvalid
	}
	if letters := []rune(strings.TrimSpace(reason)); len(letters) > 500 {
		reason = string(letters[:500])
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE shared_build_chat_actions a
			SET state = $5, reason = $6, turn_id = CASE WHEN $7 = '' THEN a.turn_id ELSE $7 END, updated_at = now()
			FROM shared_build_chats c
			WHERE c.session_id = a.session_id AND c.owner_user_id = $1 AND c.host_device_id = $2
			  AND a.session_id = $3 AND a.id = $4 AND a.state IN ('waiting', 'taken')
		`, ownerID, deviceID, sessionID, actionID, state, reason, turnID)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			return err
		}
		return tellSharedBuildChatTx(ctx, tx, AccountTopicSharedBuildChatHere, sessionID, ownerID)
	})
}

// SharedBuildChatPreviewHost says which computer to ask for a preview. Everyone the chat is shared with may look at it,
// and it exists only while the chat runs on a computer of its own.
func (db *Database) SharedBuildChatPreviewHost(ctx context.Context, userID, sessionID string) (ownerID, deviceID string, err error) {
	sessionID, err = validSharedBuildChatID(sessionID)
	if err != nil {
		return "", "", err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		if !place.InMachine || place.HostDeviceID == "" {
			return ErrSharedBuildChatNoMachine
		}
		ownerID, deviceID = place.OwnerID, place.HostDeviceID
		return nil
	})
	return ownerID, deviceID, err
}

// HandOverSharedBuildChat asks someone the chat is shared with to carry on with it in a copy of their own, or takes that
// back. It gives them nothing they couldn't do already.
func (db *Database) HandOverSharedBuildChat(ctx context.Context, ownerUserID, sessionID, userID string, on bool) (*BuildChatShareState, error) {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return nil, err
	}
	var out *BuildChatShareState
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		place, err := sharedBuildChatForTx(ctx, tx, ownerUserID, sessionID)
		if err != nil {
			return err
		}
		if place.Level != "owner" {
			return ErrSharedBuildChatNotFound
		}
		changed, err := tx.ExecContext(ctx, `
			UPDATE shared_build_chat_viewers SET handed_at = CASE WHEN $3 THEN now() END WHERE session_id = $1 AND user_id = $2
		`, sessionID, userID, on)
		if err != nil {
			return err
		}
		if count, err := changed.RowsAffected(); err != nil || count == 0 {
			return errors.Join(err, ErrSharedBuildChatInvalid)
		}
		if err := notifySharedBuildChatUsersTx(ctx, tx, sessionID, []string{userID, ownerUserID}); err != nil {
			return err
		}
		out, err = readBuildChatShareTx(ctx, tx, ownerUserID, sessionID)
		return err
	})
	return out, err
}
