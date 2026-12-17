package db

import "time"

type AgentThread struct {
	PromotedProjectID   *string   `json:"promoted_project_id,omitempty"`
	ID                  string    `json:"id"`
	SpaceID             string    `json:"space_id"`
	ConversationID      string    `json:"conversation_id"`
	MakerUserID         string    `json:"maker_user_id"`
	Main                bool      `json:"main"`
	Open                bool      `json:"open"`
	Imported            bool      `json:"imported"`
	Importing           bool      `json:"importing"`
	Title               *string   `json:"title"`
	TitleBy             *string   `json:"title_by"`
	SessionVersion      int64     `json:"session_version"`
	LastSeq             int64     `json:"last_seq"`
	ReadSeq             int64     `json:"read_seq"`
	EnvironmentRevision int64     `json:"environment_revision"`
	EnvironmentEnabled  bool      `json:"environment_enabled"`
	RunMessageID        *string   `json:"run_message_id"`
	ActiveTurnID        *string   `json:"active_turn_id"`
	ActiveTurnSeq       *int64    `json:"active_turn_seq"`
	RunSenderUserID     *string   `json:"run_sender_user_id"`
	LeaseUserID         *string   `json:"lease_user_id"`
	Queued              int       `json:"queued"`
	Members             []string  `json:"members"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type AgentThreadInput struct {
	Open           bool
	Imported       bool
	Members        []string
	Title          *string
	IdempotencyKey string
}

type AgentThreadPatch struct {
	Open  *bool
	Title *string
}
