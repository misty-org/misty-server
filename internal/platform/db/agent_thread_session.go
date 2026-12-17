package db

import (
	"context"
	"database/sql"
)

func (db *Database) AgentThreadSession(ctx context.Context, userID, spaceID, conversationID, threadID string) (AgentSession, error) {
	var out AgentSession
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false)
		if err != nil {
			return err
		}
		var stored []byte
		var scope string
		if ch.canSend {
			scope, err = agentSessionScopeTx(ctx, tx, ch, userID, threadID)
			if err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN session_by=$2 AND session_scope=$3 AND session_scope<>'' THEN session_state END,session_version FROM space_agent_threads WHERE id=$1`, threadID, userID, scope).
			Scan(&stored, &out.Version); err != nil {
			return err
		}
		out.Body, err = db.openAtRest("space_agent_threads", "session_state", threadID, stored)
		return err
	})
	return out, err
}

func (db *Database) PutAgentThreadSession(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentSessionWrite) (int64, error) {
	next := int64(0)
	body, err := cleanAgentBody(in.Body, MaxAgentSessionBytes)
	if err != nil {
		return 0, err
	}
	stored, err := db.sealAtRest("space_agent_threads", "session_state", threadID, body)
	if err != nil {
		return 0, err
	}
	if in.Expected < 0 || in.Version != in.Expected+1 {
		return 0, ErrSpaceInvalid
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if channel.outsider {
			return ErrAgentProjectMember
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if lease.messageID != "" {
			if err = validateAgentRunTx(ctx, tx, channel, threadID, lease); err != nil {
				return err
			}
		}
		var current, previous int64
		var previousBy sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT session_version,COALESCE(octet_length(session_state),0),session_by FROM space_agent_threads WHERE id=$1`,
			threadID).Scan(&current, &previous, &previousBy); err != nil {
			return err
		}
		if in.Expected != current {
			return AgentSessionStaleError{Version: current}
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(stored))-previous); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_agent_threads SET session_state=$2,session_by=$3,
			session_version=$4,session_scope=(SELECT session_scope FROM space_agent_leases WHERE thread_id=$1),updated_at=now() WHERE id=$1 RETURNING session_version`, threadID, stored, userID, in.Version).Scan(&next); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if previousBy.Valid && previousBy.String != userID {
			return syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, previousBy.String)
		}
		return nil
	})
	return next, err
}
