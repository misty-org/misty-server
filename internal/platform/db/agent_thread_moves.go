package db

import (
	"context"
	"database/sql"
)

type AgentMove struct {
	ClientNonce   string
	ToTurnNonce   string
	FolderVersion int64
	ConnectionID  string
}

func grantAgentMoveLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID, userID, connectionID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_leases(thread_id,user_id,connection_id,message_id,move) VALUES($1,$2,$3,NULL,TRUE)`,
		threadID, userID, connectionID); err != nil {
		return err
	}
	return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.lease", threadID, map[string]any{"user_id": userID})
}

func (db *Database) TakeAgentMoveLease(ctx context.Context, userID, spaceID, conversationID, threadID, connectionID string, conns AgentConnections) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if err := requireLegacyFolderTx(ctx, tx, channel, threadID); err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if thread.importing {
			return ErrAgentImporting
		}
		if connectionID == "" || conns == nil || !conns.Live(userID, connectionID) {
			return ErrAgentNoConnection
		}
		lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
		if err != nil {
			return err
		}
		if lease != nil {
			if lease.moving && lease.userID == userID && lease.connectionID == connectionID {
				return nil
			}
			return ErrAgentThreadBusy
		}
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_queue WHERE thread_id=$1)`, threadID).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return ErrAgentThreadBusy
		}
		return grantAgentMoveLeaseTx(ctx, tx, channel, threadID, userID, connectionID)
	})
}

func (db *Database) RecordAgentMove(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentMove) (*AgentThreadMessage, error) {
	var out *AgentThreadMessage
	nonce, err := cleanAgentNonce(in.ClientNonce)
	if err != nil {
		return nil, err
	}
	to, err := cleanAgentNonce(in.ToTurnNonce)
	if err != nil {
		return nil, err
	}
	if in.FolderVersion < 1 {
		return nil, ErrSpaceInvalid
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if err := requireLegacyFolderTx(ctx, tx, channel, threadID); err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if out, err = db.agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out != nil {
			if out != nil && (out.Kind != "move" || out.ToTurnNonce != to) {
				return ErrSpaceInvalid
			}
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if !lease.moving {
			return ErrAgentNotRunner
		}
		var turn, version bool
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM space_agent_messages WHERE thread_id=$1 AND kind='agent' AND client_nonce=$2),
			EXISTS(SELECT 1 FROM space_agent_thread_manifests WHERE thread_id=$1 AND version=$3)`,
			threadID, to, in.FolderVersion).Scan(&turn, &version); err != nil {
			return err
		}
		if !turn || !version {
			return ErrSpaceInvalid
		}
		folderVersion := in.FolderVersion
		out = &AgentThreadMessage{SenderUserID: userID, Kind: "move", ClientNonce: nonce, ToTurnNonce: to, FolderVersion: &folderVersion}
		return db.insertAgentMessageTx(ctx, tx, channel, threadID, out)
	})
	return out, err
}
