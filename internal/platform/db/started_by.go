package db

import (
	"encoding/json"
	"strings"
)

// StartedBy names the run that started an agent, and the conversation it did that for. An agent that a chat on another
// computer started has no Bot.
type StartedBy struct {
	BotID          string `json:"bot_id"`
	ConversationID string `json:"conversation_id"`
	RunID          string `json:"run_id"`
}

// startedByArg is what the database keeps of by, and nil when no Bot is behind it.
func startedByArg(by *StartedBy) (any, error) {
	if by == nil {
		return nil, nil
	}
	if strings.TrimSpace(by.BotID+by.ConversationID) == "" || len(by.BotID) > 128 || len(by.ConversationID) > 128 || len(by.RunID) > 128 {
		return nil, ErrOwnerSyncInvalid
	}
	raw, err := json.Marshal(by)
	return string(raw), err
}

func readStartedBy(raw []byte, by **StartedBy) error {
	if raw == nil {
		return nil
	}
	return json.Unmarshal(raw, by)
}
