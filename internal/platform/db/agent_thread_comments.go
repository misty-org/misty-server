package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// PostAgentThreadComment appends human discussion only. Do not dispatch a
// message, claim a queue entry, inspect mentions or touch an active lease.
func (db *Database) PostAgentThreadComment(ctx context.Context, userID, spaceID, conversationID, threadID, nonce, text string) (*AgentThreadMessage, error) {
	if _, err := cleanAgentNonce(nonce); err != nil || strings.TrimSpace(text) == "" || !utf8.ValidString(text) {
		return nil, ErrSpaceInvalid
	}
	body, err := json.Marshal(struct {
		Version int    `json:"v"`
		Text    string `json:"text"`
	}{1, text})
	if err != nil || len(body) > MaxAgentMessageBytes {
		return nil, ErrSpaceInvalid
	}
	var saved *AgentThreadMessage
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canComment {
			return ErrSpaceForbidden
		}
		if thread.importing {
			return ErrAgentImporting
		}
		existing, err := db.agentMessageByNonceTx(ctx, tx, threadID, userID, nonce)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Kind != "comment" || !bytes.Equal(existing.Body, body) {
				return ErrSpaceInvalid
			}
			saved = existing
			return nil
		}
		queued, err := db.agentQueueEntryByNonceTx(ctx, tx, threadID, userID, nonce)
		if err != nil {
			return err
		}
		if queued != nil {
			return ErrSpaceInvalid
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(body)+atRestOverhead)); err != nil {
			return err
		}
		saved = &AgentThreadMessage{SenderUserID: userID, Kind: "comment", Body: body, ClientNonce: nonce}
		return db.insertAgentMessageTx(ctx, tx, channel, threadID, saved)
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}
