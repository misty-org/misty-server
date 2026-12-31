package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/misty-org/misty-server/internal/avatars"
)

type AccountExportSpace struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

type AccountExportProfile struct {
	ID               string             `json:"id"`
	Username         string             `json:"username"`
	Email            string             `json:"email"`
	AvatarVersion    int64              `json:"avatar_version"`
	AvatarDecoration avatars.Decoration `json:"avatar_decoration"`
	BannerVersion    int64              `json:"banner_version"`
	BuddyName        string             `json:"buddy_name,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
}

type AccountExportAsset struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	ParentID  string    `json:"parent_id"`
	Filename  string    `json:"filename"`
	ObjectKey string    `json:"-"`
	MIMEType  string    `json:"mime_type"`
	ByteSize  int64     `json:"byte_size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

type AccountExportMessage struct {
	ID        string          `json:"id"`
	SpaceID   string          `json:"space_id"`
	Content   json.RawMessage `json:"content"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type AccountExportConversation struct {
	ID          string            `json:"id"`
	WorkspaceID string            `json:"workspace_id"`
	Title       string            `json:"title"`
	EngineID    string            `json:"engine_id"`
	CreatedAt   time.Time         `json:"created_at"`
	Turns       []json.RawMessage `json:"turns"`
}

type AccountExportMemoryFile struct {
	ID           string     `json:"id"`
	SpaceID      *string    `json:"space_id,omitempty"`
	Path         string     `json:"path"`
	Content      string     `json:"content"`
	IsPublic     bool       `json:"is_public"`
	Origin       string     `json:"origin"`
	SourceDetail string     `json:"source_detail,omitempty"`
	Version      int64      `json:"version"`
	TrashedAt    *time.Time `json:"trashed_at,omitempty"`
	DepartedAt   *time.Time `json:"departed_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type AccountExportFact struct {
	ID        string    `json:"id"`
	SpaceID   string    `json:"space_id,omitempty"`
	Shared    bool      `json:"shared"`
	Statement string    `json:"statement"`
	About     []string  `json:"about"`
	LearnedAt time.Time `json:"learned_at"`
	Replaced  bool      `json:"replaced"`
}

type AccountExportBot struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Avatar             string          `json:"avatar,omitempty"`
	Provider           string          `json:"provider"`
	Model              string          `json:"model,omitempty"`
	Instructions       string          `json:"instructions,omitempty"`
	DefaultDeviceID    *string         `json:"default_device_id,omitempty"`
	UsualSpaceID       *string         `json:"usual_space_id,omitempty"`
	PermissionMode     string          `json:"permission_mode"`
	DailyMinutesLimit  int             `json:"daily_minutes_limit"`
	DailyUSDLimitCents int             `json:"daily_usd_limit_cents"`
	CardVersion        int64           `json:"card_version"`
	CardJSON           json.RawMessage `json:"card_json"`
	ArchivedAt         *time.Time      `json:"archived_at,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

type AccountExportCalendarEvent struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	Title          string          `json:"title"`
	StartAt        *time.Time      `json:"start_at,omitempty"`
	EndAt          *time.Time      `json:"end_at,omitempty"`
	DueAt          *time.Time      `json:"due_at,omitempty"`
	AllDay         bool            `json:"all_day"`
	RecurrenceJSON json.RawMessage `json:"recurrence_json"`
	Link           string          `json:"link,omitempty"`
	Location       string          `json:"location,omitempty"`
	Note           string          `json:"note,omitempty"`
	DoneAt         *time.Time      `json:"done_at,omitempty"`
	TrashedAt      *time.Time      `json:"trashed_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type AccountExportPage struct {
	ID             string          `json:"id"`
	BotID          string          `json:"bot_id,omitempty"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	SourcesJSON    json.RawMessage `json:"sources_json"`
	NotCheckedJSON json.RawMessage `json:"not_checked_json"`
	Origin         string          `json:"origin"`
	SourceDetail   string          `json:"source_detail,omitempty"`
	TrashedAt      *time.Time      `json:"trashed_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// AccountExportRules is what the account's owner lets their agents do on one page.
type AccountExportRules struct {
	Page      string          `json:"page"`
	Rules     json.RawMessage `json:"rules"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// AccountExportSharedAction is what the account did in a Build chat that someone let them work in.
type AccountExportSharedAction struct {
	ID        string          `json:"id"`
	ChatID    string          `json:"chat_id"`
	Kind      string          `json:"kind"`
	Body      json.RawMessage `json:"body"`
	State     string          `json:"state"`
	CreatedAt time.Time       `json:"created_at"`
}

type AccountPortableExport struct {
	FormatVersion int                    `json:"format_version"`
	ExportedAt    time.Time              `json:"exported_at"`
	Account       AccountExportProfile   `json:"account"`
	Settings      UserSettings           `json:"settings"`
	Spaces        []AccountExportSpace   `json:"spaces"`
	Assets        []AccountExportAsset   `json:"assets"`
	Messages      []AccountExportMessage `json:"authored_messages"`
	// Conversations are the account's own agent conversations, oldest turn first.
	Conversations  []AccountExportConversation  `json:"conversations"`
	MemoryFiles    []AccountExportMemoryFile    `json:"memory_files"`
	Facts          []AccountExportFact          `json:"facts"`
	Past           []MemoryEvent                `json:"past"`
	Bots           []AccountExportBot           `json:"bots"`
	CalendarEvents []AccountExportCalendarEvent `json:"calendar_events"`
	Pages          []AccountExportPage          `json:"pages"`
	AgentRules     []AccountExportRules         `json:"agent_rules"`
	SharedActions  []AccountExportSharedAction  `json:"shared_chat_actions"`
}

func (db *Database) AccountPortableExport(
	ctx context.Context, userID string,
) (*AccountPortableExport, error) {
	out := &AccountPortableExport{
		FormatVersion:  5,
		ExportedAt:     time.Now().UTC(),
		Spaces:         []AccountExportSpace{},
		Assets:         []AccountExportAsset{},
		Messages:       []AccountExportMessage{},
		Conversations:  []AccountExportConversation{},
		MemoryFiles:    []AccountExportMemoryFile{},
		Facts:          []AccountExportFact{},
		Past:           []MemoryEvent{},
		Bots:           []AccountExportBot{},
		CalendarEvents: []AccountExportCalendarEvent{},
		Pages:          []AccountExportPage{},
		AgentRules:     []AccountExportRules{},
		SharedActions:  []AccountExportSharedAction{},
	}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		loaders := []func(context.Context, *sql.Tx, string, *AccountPortableExport) error{
			loadExportAccountProfile,
			loadExportSettings,
			loadExportSpaces,
			loadExportAssets,
			loadExportMessages,
			loadExportConversations,
			loadExportMemoryFiles,
			loadExportFacts,
			loadExportPast,
			loadExportBots,
			loadExportCalendarEvents,
			loadExportPages,
			loadExportAgentRules,
			loadExportSharedActions,
		}
		for _, load := range loaders {
			if err := load(ctx, tx, userID, out); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func scanExportQuery(
	ctx context.Context,
	tx *sql.Tx,
	query string,
	userID string,
	scan func(*sql.Rows) error,
) error {
	rows, err := tx.QueryContext(ctx, query, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
