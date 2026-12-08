package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func agentThreadEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	var payload struct {
		ConversationID string   `json:"conversation_id"`
		ThreadID       string   `json:"thread_id"`
		ReaderUserIDs  []string `json:"reader_user_ids"`
		RemovedUserIDs []string `json:"removed_user_ids"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return false, err
	}
	if event.EventType == "agent_thread.deleted" {
		return slices.Contains(payload.ReaderUserIDs, userID), nil
	}
	if slices.Contains(payload.RemovedUserIDs, userID) {
		return true, nil
	}
	key := event.SpaceID + "\x00agent-thread\x00" + payload.ThreadID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	_, _, err := agentThreadAccessTx(ctx, tx, userID, event.SpaceID, payload.ConversationID, payload.ThreadID, false)
	switch {
	case err == nil:
		cache[key] = true
	case errors.Is(err, ErrSpaceNotFound), errors.Is(err, ErrSpaceForbidden), errors.Is(err, ErrProjectNotFound):
		cache[key] = false
	default:
		return false, err
	}
	return cache[key], nil
}
