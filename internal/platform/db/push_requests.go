package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// openAskTx finds what a phone can answer in a conversation without opening it. Nothing when that isn't one clear thing.
func openAskTx(ctx context.Context, tx *sql.Tx, targetID, sessionID string) (turn, request, ask string, err error) {
	var state string
	var document []byte
	err = tx.QueryRowContext(ctx, `SELECT turn.id,turn.state,turn.document FROM owner_agent_turns turn
		JOIN session_push_targets t ON t.user_id=turn.owner_user_id
		WHERE t.id=$1 AND turn.session_id=$2 ORDER BY turn.started_at DESC,turn.id DESC LIMIT 1`, targetID, sessionID).
		Scan(&turn, &state, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	switch state {
	case "completed", "failed":
		return turn, "", "reply", nil
	case "needs_you":
		if request, ask = openRequest(document); ask != "" {
			return turn, request, ask, nil
		}
	}
	return "", "", "", nil
}

// openRequest reads a turn's saved document for the one request that still waits, and says whether a phone can answer
// it on its notice: an "approval", or one "question".
func openRequest(document []byte) (request, ask string) {
	var doc struct {
		Events []struct {
			Kind    string `json:"kind"`
			Payload struct {
				ApprovalID string `json:"approval_id"`
				Item       struct {
					Type      string            `json:"type"`
					ID        string            `json:"id"`
					RequestID string            `json:"requestId"`
					Status    string            `json:"status"`
					Questions []json.RawMessage `json:"questions"`
					Answers   any               `json:"answers"`
				} `json:"item"`
			} `json:"payload"`
		} `json:"events"`
	}
	if json.Unmarshal(document, &doc) != nil {
		return "", ""
	}
	// The last thing said about a request counts. "other" waits too, but only the chat can show it.
	open := map[string]string{}
	for _, event := range doc.Events {
		id, item := event.Payload.ApprovalID, event.Payload.Item
		switch event.Kind {
		case "approval_request":
			if id == "" {
				return "", ""
			}
			open[id] = "approval"
		case "approval_decision":
			delete(open, id)
		case "item":
			if item.Type != "input_request" && item.Type != "proposed_plan" {
				continue
			}
			key := item.RequestID
			if key == "" {
				key = item.ID
			}
			waits := item.Status == "pending" || item.Status == "running" || item.Status == "waiting"
			switch {
			case !waits || item.Answers != nil:
				delete(open, key)
			case item.Type == "input_request" && item.RequestID != "" && len(item.Questions) == 1:
				open[key] = "question"
			default:
				open[key] = "other"
			}
		}
	}
	if len(open) != 1 {
		return "", ""
	}
	for id, kind := range open {
		if kind != "other" {
			return id, kind
		}
	}
	return "", ""
}
