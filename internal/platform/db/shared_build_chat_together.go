package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	// AccountTopicSharedBuildChatHere tells the people of a shared chat that someone came or left.
	AccountTopicSharedBuildChatHere = "shared_build_chat_here"

	sharedBuildChatHereFor = 45 * time.Second
)

// SharedBuildChatPresence is one person of the chat, its owner included.
type SharedBuildChatPresence struct {
	SharedBuildChatViewer
	Here bool `json:"here"`
}

// SharedBuildChatTogether is what everyone in a shared chat sees besides its turns.
type SharedBuildChatTogether struct {
	SessionID string                    `json:"session_id"`
	SpaceID   string                    `json:"space_id"`
	OwnerID   string                    `json:"owner_user_id"`
	People    []SharedBuildChatPresence `json:"people"`
}

// sharedBuildChatForTx gives the Space and the owner of a chat to one of its people. Anyone else gets the same answer as
// for a chat that isn't there. It locks the chat, so a change of who may read it comes before or after.
func sharedBuildChatForTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) (spaceID, ownerID string, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT c.space_id, c.owner_user_id
		FROM shared_build_chats c
		JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
		JOIN space_members owner_m ON owner_m.space_id = c.space_id AND owner_m.user_id = c.owner_user_id
		JOIN owner_agent_sessions oas ON oas.id = c.session_id AND oas.owner_user_id = c.owner_user_id AND oas.archived_at IS NULL
		JOIN users owner_u ON owner_u.id = c.owner_user_id AND owner_u.lifecycle_state = 'active'
		WHERE c.session_id = $1 AND (c.owner_user_id = $2 OR EXISTS(
			SELECT 1 FROM shared_build_chat_viewers v
			JOIN space_members sm ON sm.space_id = v.space_id AND sm.user_id = v.user_id
			WHERE v.session_id = c.session_id AND v.space_id = c.space_id AND v.user_id = $2))
		FOR UPDATE OF c
	`, sessionID, userID).Scan(&spaceID, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSharedBuildChatNotFound
	}
	return spaceID, ownerID, err
}

func validSharedBuildChatID(sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return "", ErrSharedBuildChatInvalid
	}
	return sessionID, nil
}

// SharedBuildChatTogether answers with who is here, for the owner or a chosen person.
func (db *Database) SharedBuildChatTogether(ctx context.Context, userID, sessionID string) (*SharedBuildChatTogether, error) {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return nil, err
	}
	out := &SharedBuildChatTogether{SessionID: sessionID, People: []SharedBuildChatPresence{}}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		if out.SpaceID, out.OwnerID, err = sharedBuildChatForTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var person SharedBuildChatPresence
			if err := rows.Scan(&person.UserID, &person.Username, &person.AvatarVersion, &person.Here); err != nil {
				return err
			}
			person.Name = person.Username
			out.People = append(out.People, person)
			return nil
		}, `
			SELECT u.id, u.username, u.avatar_version, EXISTS(
			           SELECT 1 FROM device_presence p WHERE p.user_id = u.id AND p.role <> 'host')
			FROM users u WHERE u.id = $2
			UNION ALL
			(SELECT u.id, u.username, u.avatar_version, COALESCE(v.here_at > now() - make_interval(secs => $3), false)
			FROM shared_build_chat_viewers v
			JOIN space_members sm ON sm.space_id = v.space_id AND sm.user_id = v.user_id
			JOIN users u ON u.id = v.user_id AND u.lifecycle_state = 'active'
			WHERE v.session_id = $1 ORDER BY u.username, u.id)
		`, sessionID, out.OwnerID, sharedBuildChatHereFor.Seconds())
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// HereInSharedBuildChat keeps a person shown as here for a while. The others only hear of it when something changed.
func (db *Database) HereInSharedBuildChat(ctx context.Context, userID, sessionID string, here bool) error {
	sessionID, err := validSharedBuildChatID(sessionID)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, ownerID, err := sharedBuildChatForTx(ctx, tx, userID, sessionID)
		if err != nil || ownerID == userID {
			return err
		}
		var wasHere bool
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(here_at > now() - make_interval(secs => $3), false)
			FROM shared_build_chat_viewers WHERE session_id = $1 AND user_id = $2
		`, sessionID, userID, sharedBuildChatHereFor.Seconds()).Scan(&wasHere); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE shared_build_chat_viewers SET here_at = CASE WHEN $3 THEN now() END WHERE session_id = $1 AND user_id = $2
		`, sessionID, userID, here); err != nil {
			return err
		}
		if wasHere == here {
			return nil
		}
		return tellSharedBuildChatTx(ctx, tx, sessionID, ownerID)
	})
}

// tellSharedBuildChatTx tells everyone in the chat, its owner included, and nobody else in the Space, that someone came or left.
func tellSharedBuildChatTx(ctx context.Context, tx *sql.Tx, sessionID, ownerID string) error {
	people, err := sharedBuildChatViewerIDsTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	for _, person := range append(people, ownerID) {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: person, Topic: AccountTopicSharedBuildChatHere, ID: sessionID}); err != nil {
			return err
		}
	}
	return nil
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
		_, ownerID, err := sharedBuildChatForTx(ctx, tx, ownerUserID, sessionID)
		if err != nil {
			return err
		}
		if ownerID != ownerUserID {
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
