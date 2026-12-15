package db

import (
	"context"
	"database/sql"
	"strings"
)

func cleanThreadMembers(makerID string, members []string) ([]string, error) {
	seen := map[string]bool{makerID: true}
	out := []string{makerID}
	for _, member := range members {
		member = strings.TrimSpace(member)
		if member == "" {
			return nil, ErrSpaceInvalid
		}
		if !seen[member] {
			seen[member] = true
			out = append(out, member)
		}
	}
	if len(out) > MaxAgentThreadMembers {
		return nil, ErrSpaceInvalid
	}
	return out, nil
}

func requireChannelReadersTx(ctx context.Context, tx *sql.Tx, conversationID string, userIDs []string) error {
	for _, userID := range userIDs {
		var reader bool
		if err := tx.QueryRowContext(ctx, `SELECT misty_can_read_space_conversation($1,$2)`, conversationID, userID).Scan(&reader); err != nil {
			return err
		}
		if !reader {
			return ErrSpaceInvalid
		}
	}
	return nil
}

func removedReaders(before, after []string) []string {
	kept := map[string]bool{}
	for _, userID := range after {
		kept[userID] = true
	}
	removed := []string{}
	for _, userID := range before {
		if !kept[userID] {
			removed = append(removed, userID)
		}
	}
	return removed
}

func (db *Database) DeleteAgentThread(ctx context.Context, userID, spaceID, conversationID, threadID string) (string, error) {
	leaseConnection, _, err := db.RemoveAgentThread(ctx, userID, spaceID, conversationID, threadID)
	return leaseConnection, err
}

func (db *Database) RemoveAgentThread(ctx context.Context, userID, spaceID, conversationID, threadID string) (string, []string, error) {
	var leaseConnection string
	var chunkKeys []string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if thread.main || mentionThread(threadID) {
			return ErrAgentMainThread
		}
		if thread.makerID != userID && !channel.manage {
			return ErrSpaceForbidden
		}
		readers, err := agentThreadReadersTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT connection_id FROM space_agent_leases WHERE thread_id=$1),'')`, threadID).
			Scan(&leaseConnection); err != nil {
			return err
		}
		if chunkKeys, err = agentThreadChunkKeysTx(ctx, tx, threadID); err != nil {
			return err
		}
		if leaseConnection != "" {
			held, err := agentLeaseTx(ctx, tx, threadID)
			if err != nil {
				return err
			}
			if held != nil && held.userID != userID {
				return ErrAgentThreadBusy
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_agent_threads WHERE id=$1`, threadID); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.deleted", threadID,
			map[string]any{"reader_user_ids": readers})
	})
	if err != nil {
		chunkKeys = nil
	}
	return leaseConnection, chunkKeys, err
}

func (db *Database) SetAgentThreadMember(ctx context.Context, userID, spaceID, conversationID, threadID, memberID string, member bool) (AgentThread, error) {
	return AgentThread{}, ErrSpaceInvalid
}
