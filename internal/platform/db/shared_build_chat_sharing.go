package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
)

// checkShareableBuildSessionTx verifies sessionID belongs to ownerUserID and is a plain Build chat
// (NEVER a Bot, helper/subagent, or page chat).
func checkShareableBuildSessionTx(ctx context.Context, tx *sql.Tx, ownerUserID, sessionID string) (title, engineID string, err error) {
	var workspaceID string
	var startedBy []byte
	var archivedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT workspace_id, title, engine_id, started_by, archived_at
		FROM owner_agent_sessions
		WHERE id = $1 AND owner_user_id = $2
	`, sessionID, ownerUserID).Scan(&workspaceID, &title, &engineID, &startedBy, &archivedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && archivedAt.Valid) {
		return "", "", ErrSharedBuildChatNotFound
	}
	if err != nil {
		return "", "", err
	}
	if hasNonShareablePrefix(workspaceID) || hasNonShareablePrefix(sessionID) || startedByForbidsShare(startedBy) {
		return "", "", ErrSharedBuildChatForbidden
	}
	var isBotOrHelper bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM owner_bots WHERE owner_user_id = $1 AND thread_id = $2)
		    OR EXISTS(SELECT 1 FROM owner_bot_conversations WHERE owner_user_id = $1 AND id = $2)
		    OR EXISTS(SELECT 1 FROM owner_agent_turns WHERE session_id = $2 AND (bot_id <> '' OR job_id <> ''))
	`, ownerUserID, sessionID).Scan(&isBotOrHelper); err != nil {
		return "", "", err
	}
	if isBotOrHelper {
		return "", "", ErrSharedBuildChatForbidden
	}
	return title, engineID, nil
}

func sharedBuildChatViewerIDsTx(ctx context.Context, tx *sql.Tx, sessionID string) ([]string, error) {
	return idsTx(ctx, tx, `SELECT user_id FROM shared_build_chat_viewers WHERE session_id = $1 ORDER BY user_id`, sessionID)
}

func notifySharedBuildChatUsersTx(ctx context.Context, tx *sql.Tx, sessionID string, userIDs []string) error {
	seen := map[string]bool{}
	for _, uid := range userIDs {
		uid = strings.TrimSpace(uid)
		if uid == "" || seen[uid] {
			continue
		}
		seen[uid] = true
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: uid,
			Topic:  AccountTopicSharedBuildChat,
			ID:     sessionID,
		}); err != nil {
			return err
		}
	}
	return nil
}

// notifySharedBuildChatViewersTx wakes every current viewer of sessionID via AccountEvent (never space_events).
func notifySharedBuildChatViewersTx(ctx context.Context, tx *sql.Tx, sessionID string) error {
	viewers, err := sharedBuildChatViewerIDsTx(ctx, tx, sessionID)
	if err != nil || len(viewers) == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chats SET updated_at = now() WHERE session_id = $1`, sessionID); err != nil {
		return err
	}
	return notifySharedBuildChatUsersTx(ctx, tx, sessionID, viewers)
}

// revokeSharedBuildChatTx deletes any share of sessionID and immediately notifies all former viewers.
func revokeSharedBuildChatTx(ctx context.Context, tx *sql.Tx, ownerUserID, sessionID string) error {
	viewers, err := sharedBuildChatViewerIDsTx(ctx, tx, sessionID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM shared_build_chats WHERE session_id = $1 AND owner_user_id = $2`,
		sessionID, ownerUserID); err != nil {
		return err
	}
	if len(viewers) == 0 {
		return nil
	}
	return notifySharedBuildChatUsersTx(ctx, tx, sessionID, append(viewers, ownerUserID))
}

// notifySharedBuildChatsOnMemberDepartureTx emits AccountEvents (never space_events) for any
// shared Build chat affected when departingUserID leaves or is removed from spaceID.
// Call immediately before deleting from space_members (whose FK cascades remove the rows).
func notifySharedBuildChatsOnMemberDepartureTx(ctx context.Context, tx *sql.Tx, spaceID, departingUserID string) error {
	type pair struct{ sessionID, userID string }
	var targets []pair
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var p pair
		if err := rows.Scan(&p.sessionID, &p.userID); err != nil {
			return err
		}
		targets = append(targets, p)
		return nil
	}, `
		SELECT v.session_id, v.user_id
		FROM shared_build_chats c
		JOIN shared_build_chat_viewers v ON v.session_id = c.session_id
		WHERE c.space_id = $1 AND c.owner_user_id = $2
		UNION
		SELECT v.session_id, v.user_id
		FROM shared_build_chat_viewers v
		WHERE v.space_id = $1 AND v.user_id = $2
		UNION
		SELECT c.session_id, c.owner_user_id
		FROM shared_build_chat_viewers v
		JOIN shared_build_chats c ON c.session_id = v.session_id
		WHERE v.space_id = $1 AND v.user_id = $2
	`, spaceID, departingUserID); err != nil {
		return err
	}
	for _, t := range targets {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: t.userID,
			Topic:  AccountTopicSharedBuildChat,
			ID:     t.sessionID,
		}); err != nil {
			return err
		}
	}
	return nil
}

func readBuildChatShareTx(ctx context.Context, tx *sql.Tx, ownerUserID, sessionID string) (*BuildChatShareState, error) {
	out := &BuildChatShareState{
		SessionID: sessionID,
		Shared:    false,
		Viewers:   []SharedBuildChatViewer{},
	}
	var spaceID, spaceName string
	var updatedAt time.Time
	err := tx.QueryRowContext(ctx, `
		SELECT c.space_id, s.name, c.updated_at, c.in_machine
		FROM shared_build_chats c
		JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
		JOIN space_members sm ON sm.space_id = c.space_id AND sm.user_id = c.owner_user_id
		WHERE c.session_id = $1 AND c.owner_user_id = $2
	`, sessionID, ownerUserID).Scan(&spaceID, &spaceName, &updatedAt, &out.InMachine)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.SpaceID = spaceID
	out.SpaceName = spaceName
	out.UpdatedAt = &updatedAt
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var v SharedBuildChatViewer
		if err := rows.Scan(&v.UserID, &v.Username, &v.AvatarVersion, &v.Level, &v.HandedAt); err != nil {
			return err
		}
		v.Name = v.Username
		out.Viewers = append(out.Viewers, v)
		return nil
	}, `
		SELECT v.user_id, u.username, u.avatar_version, v.level, v.handed_at
		FROM shared_build_chat_viewers v
		JOIN space_members sm ON sm.space_id = v.space_id AND sm.user_id = v.user_id
		JOIN users u ON u.id = v.user_id AND u.lifecycle_state = 'active'
		WHERE v.session_id = $1 AND v.space_id = $2
		ORDER BY u.username ASC, v.user_id ASC
	`, sessionID, spaceID); err != nil {
		return nil, err
	}
	out.Shared = len(out.Viewers) > 0
	return out, nil
}

// GetBuildChatShare returns the current read-only share settings for the owner's Build chat.
func (db *Database) GetBuildChatShare(ctx context.Context, ownerUserID, sessionID string) (*BuildChatShareState, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return nil, ErrSharedBuildChatInvalid
	}
	var out *BuildChatShareState
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := ownerAgentSessionTx(ctx, tx, ownerUserID, sessionID); err != nil {
			if errors.Is(err, ErrOwnerSyncNotFound) {
				return ErrSharedBuildChatNotFound
			}
			return err
		}
		var err error
		out, err = readBuildChatShareTx(ctx, tx, ownerUserID, sessionID)
		return err
	})
	return out, err
}

// SetBuildChatShare sets the Space and the chosen people of a shared Build chat, and what each may do. Working in it is
// only for a chat that runs on a computer of its own, which machineOn says: the owner's computer it runs on, when it is
// that computer that asks. An empty list ends sharing immediately. Refuses Bot, helper, and page chats.
func (db *Database) SetBuildChatShare(
	ctx context.Context,
	ownerUserID, sessionID, spaceID string,
	people []SharedBuildChatPerson,
	machineOn string,
) (*BuildChatShareState, error) {
	sessionID = strings.TrimSpace(sessionID)
	spaceID = strings.TrimSpace(spaceID)
	if sessionID == "" || len(sessionID) > 128 {
		return nil, ErrSharedBuildChatInvalid
	}
	cleanViewers := make([]string, 0, len(people))
	levels := make(map[string]string, len(people))
	for _, person := range people {
		uid := strings.TrimSpace(person.UserID)
		if uid == "" || uid == ownerUserID || slices.Contains(cleanViewers, uid) {
			continue
		}
		switch person.Level {
		case "", SharedBuildChatRead:
			levels[uid] = SharedBuildChatRead
		case SharedBuildChatWork:
			levels[uid] = SharedBuildChatWork
		default:
			return nil, ErrSharedBuildChatInvalid
		}
		if len(cleanViewers) >= maxSharedBuildChatViewers {
			return nil, ErrSharedBuildChatInvalid
		}
		cleanViewers = append(cleanViewers, uid)
	}

	var out *BuildChatShareState
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		title, engineID, err := checkShareableBuildSessionTx(ctx, tx, ownerUserID, sessionID)
		if err != nil {
			return err
		}
		previousViewers, err := sharedBuildChatViewerIDsTx(ctx, tx, sessionID)
		if err != nil {
			return err
		}

		if len(cleanViewers) == 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM shared_build_chats WHERE session_id = $1 AND owner_user_id = $2`,
				sessionID, ownerUserID); err != nil {
				return err
			}
			if err := notifySharedBuildChatUsersTx(ctx, tx, sessionID, append(previousViewers, ownerUserID)); err != nil {
				return err
			}
			out = &BuildChatShareState{
				SessionID: sessionID,
				Shared:    false,
				Viewers:   []SharedBuildChatViewer{},
			}
			return nil
		}

		if spaceID == "" {
			return ErrSharedBuildChatInvalid
		}
		var ownerInSpace bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM space_members sm
				JOIN spaces s ON s.id = sm.space_id AND s.lifecycle_state = 'active'
				WHERE sm.space_id = $1 AND sm.user_id = $2
			)
		`, spaceID, ownerUserID).Scan(&ownerInSpace); err != nil {
			return err
		}
		if !ownerInSpace {
			return ErrSpaceNotFound
		}

		for _, vid := range cleanViewers {
			var memberOK bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM space_members sm
					JOIN users u ON u.id = sm.user_id AND u.lifecycle_state = 'active'
					WHERE sm.space_id = $1 AND sm.user_id = $2
				)
			`, spaceID, vid).Scan(&memberOK); err != nil {
				return err
			}
			if !memberOK {
				return ErrSharedBuildChatInvalid
			}
		}

		cleanTitle := sharedBuildChatTitle(title)
		cleanEngine := strings.TrimSpace(engineID)
		if len(cleanEngine) > 128 {
			cleanEngine = cleanEngine[:128]
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO shared_build_chats (session_id, owner_user_id, space_id, title, engine_id, updated_at)
			VALUES ($1, $2, $3, $4, $5, now())
			ON CONFLICT (session_id) DO UPDATE SET
				space_id = EXCLUDED.space_id,
				title = EXCLUDED.title,
				engine_id = EXCLUDED.engine_id,
				updated_at = now()
		`, sessionID, ownerUserID, spaceID, cleanTitle, cleanEngine); err != nil {
			return err
		}
		if machineOn != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chats SET in_machine = true, host_device_id = $2 WHERE session_id = $1`,
				sessionID, machineOn); err != nil {
				return err
			}
		}
		var inMachine bool
		if err := tx.QueryRowContext(ctx, `SELECT in_machine FROM shared_build_chats WHERE session_id = $1 FOR UPDATE`, sessionID).Scan(&inMachine); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shared_build_chat_viewers WHERE session_id = $1 AND (space_id <> $2 OR NOT (user_id = ANY($3)))`,
			sessionID, spaceID, pq.Array(cleanViewers)); err != nil {
			return err
		}
		for _, vid := range cleanViewers {
			if levels[vid] == SharedBuildChatWork && !inMachine {
				return ErrSharedBuildChatNoMachine
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO shared_build_chat_viewers (session_id, space_id, user_id, level)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (session_id, user_id) DO UPDATE SET level = EXCLUDED.level
			`, sessionID, spaceID, vid, levels[vid]); err != nil {
				return err
			}
		}
		// What someone sent before they lost the right to work in the chat isn't carried out any more.
		if _, err := tx.ExecContext(ctx, `UPDATE shared_build_chat_actions a SET state = 'refused', reason = 'You can only read this chat now.', updated_at = now()
			WHERE a.session_id = $1 AND a.state = 'waiting' AND NOT EXISTS(
			    SELECT 1 FROM shared_build_chat_viewers v WHERE v.session_id = $1 AND v.user_id = a.user_id AND v.level = 'work')`, sessionID); err != nil {
			return err
		}

		toNotify := make([]string, 0, len(previousViewers)+len(cleanViewers)+1)
		toNotify = append(toNotify, previousViewers...)
		toNotify = append(toNotify, cleanViewers...)
		toNotify = append(toNotify, ownerUserID)
		if err := notifySharedBuildChatUsersTx(ctx, tx, sessionID, toNotify); err != nil {
			return err
		}
		out, err = readBuildChatShareTx(ctx, tx, ownerUserID, sessionID)
		return err
	})
	return out, err
}

// DeleteBuildChatShare ends sharing for sessionID immediately and notifies previous viewers.
func (db *Database) DeleteBuildChatShare(ctx context.Context, ownerUserID, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return ErrSharedBuildChatInvalid
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := ownerAgentSessionTx(ctx, tx, ownerUserID, sessionID); err != nil {
			if errors.Is(err, ErrOwnerSyncNotFound) {
				return ErrSharedBuildChatNotFound
			}
			return err
		}
		return revokeSharedBuildChatTx(ctx, tx, ownerUserID, sessionID)
	})
}
