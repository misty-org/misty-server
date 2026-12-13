package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func (db *Database) PostSpaceCoreReport(ctx context.Context, userID, spaceID, taskID, content string, report json.RawMessage) error {
	nonce, err := cleanAgentNonce("report:" + taskID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]any{"v": 1, "text": content, "report": report})
	if err != nil {
		return err
	}
	body, err := cleanAgentBody(raw, MaxAgentMessageBytes)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var conversationID, threadID string
		err := tx.QueryRowContext(ctx, `SELECT t.channel_id,t.id FROM space_orchestrators o
			JOIN space_agent_threads t ON t.channel_id=o.conversation_id AND t.main
			WHERE o.space_id=$1`, spaceID).Scan(&conversationID, &threadID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if existing, err := db.agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || existing != nil {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(body)+atRestOverhead)); err != nil {
			return err
		}
		return db.insertAgentMessageTx(ctx, tx, channel, threadID, &AgentThreadMessage{
			SenderUserID: userID, Kind: "report", Body: body, ClientNonce: nonce,
		})
	})
}
