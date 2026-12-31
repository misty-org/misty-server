package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/avatars"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

const (
	MaxMessageChars      = 4000
	MaxMessageFiles      = 10
	MaxSpaceStorageBytes = int64(1_000_000_000)
)

var (
	ErrSpaceNotFound        = errors.New("space not found")
	ErrSpaceForbidden       = errors.New("space permission denied")
	ErrSpaceBanned          = errors.New("user is banned from this space")
	ErrSpaceLimit           = errors.New("space limit reached")
	ErrSpaceOwnershipLimit  = errors.New("space ownership limit reached")
	ErrSpaceCountLimit      = errors.New("spaces limit reached")
	ErrSpacePeopleLimit     = errors.New("space member limit reached")
	ErrSpaceConflict        = errors.New("space resource version conflict")
	ErrSpaceInviteNotFound  = errors.New("space invitation not found")
	ErrSpaceInviteeNotFound = errors.New("no misty account found for invitee email")
	ErrSpaceInviteExpired   = errors.New("space invitation expired")
	ErrSpaceInvalid         = errors.New("invalid space data")
	ErrContentNotAllowed    = errors.New("content not allowed")
	ErrUserNotFound         = errors.New("user not found")
)

type Space struct {
	ID                 string             `json:"id"`
	OwnerUserID        string             `json:"owner_user_id"`
	Name               string             `json:"name"`
	GeneralName        string             `json:"general_channel_name"`
	GeneralTopic       string             `json:"general_channel_topic,omitempty"`
	Role               string             `json:"role"`
	MemberCount        int                `json:"member_count"`
	PendingCount       int                `json:"pending_count"`
	IsShared           bool               `json:"is_shared"`
	AvatarVersion      int64              `json:"avatar_version"`
	AvatarDecoration   avatars.Decoration `json:"avatar_decoration"`
	TrashRetentionDays int                `json:"trash_retention_days"`
	CreatedAt          time.Time          `json:"created_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
	Permissions        []string           `json:"permissions"`
}

type SpaceMember struct {
	PortraitSlot       *int               `json:"portrait_slot"`
	SpaceID            string             `json:"space_id"`
	UserID             string             `json:"user_id"`
	Name               string             `json:"name"`
	Username           string             `json:"username"`
	DisplayName        string             `json:"display_name,omitempty"`
	Nickname           string             `json:"nickname,omitempty"`
	AboutMe            string             `json:"about_me,omitempty"`
	Pronouns           string             `json:"pronouns,omitempty"`
	Email              string             `json:"email"`
	Role               string             `json:"role"`
	JoinedAt           time.Time          `json:"joined_at"`
	ReadSeq            int64              `json:"read_message_seq"`
	AvatarVersion      int64              `json:"avatar_version"`
	SpaceAvatarVersion int64              `json:"space_avatar_version,omitempty"`
	BannerVersion      int64              `json:"banner_version,omitempty"`
	AvatarDecoration   avatars.Decoration `json:"avatar_decoration"`
	TimedOutUntil      *time.Time         `json:"timed_out_until,omitempty"`
	RoleIDs            []string           `json:"role_ids"`
}

type SpaceInvitation struct {
	ID              string    `json:"id"`
	SpaceID         string    `json:"space_id"`
	SpaceName       string    `json:"space_name"`
	InvitedUserID   *string   `json:"invited_user_id"`
	InvitedUserName *string   `json:"invited_user_name"`
	InvitedEmail    string    `json:"invited_email"`
	ByAccount       bool      `json:"by_account,omitempty"`
	InvitedByUserID string    `json:"invited_by_user_id"`
	InviterName     string    `json:"inviter_name,omitempty"`
	Emailed         bool      `json:"emailed,omitempty"`
	Link            string    `json:"link,omitempty"`
	ExpiresAt       time.Time `json:"expires_at"`
	CreatedAt       time.Time `json:"created_at"`
}

type SpaceInvitationPreview struct {
	MemberCount  int       `json:"member_count"`
	ChannelCount int       `json:"channel_count"`
	SpaceName    string    `json:"space_name"`
	InviterName  string    `json:"inviter_name"`
	InvitedEmail string    `json:"invited_email"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type MessageSpan struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	UserID string `json:"user_id,omitempty"`
	RoleID string `json:"role_id,omitempty"`
	Label  string `json:"label,omitempty"`
	URL    string `json:"url,omitempty"`
}

type SpaceMessage struct {
	Seq                    int64                  `json:"seq"`
	ID                     string                 `json:"id"`
	ClientNonce            string                 `json:"client_nonce,omitempty"`
	SpaceID                string                 `json:"space_id"`
	ConversationID         string                 `json:"conversation_id,omitempty"`
	ConversationAudience   string                 `json:"conversation_audience,omitempty"`
	SenderUserID           string                 `json:"sender_user_id"`
	SenderName             string                 `json:"sender_name"`
	SenderAvatarVersion    int64                  `json:"sender_avatar_version,omitempty"`
	SenderAvatarDecoration avatars.Decoration     `json:"sender_avatar_decoration"`
	SenderKind             string                 `json:"sender_kind"`
	SystemKind             string                 `json:"system_kind,omitempty"`
	Sender                 SpaceMessageSender     `json:"sender"`
	Content                []MessageSpan          `json:"content"`
	ArtifactIDs            []string               `json:"-"`
	Artifacts              []MessageArtifact      `json:"artifacts"`
	Attachments            []MessageAttachment    `json:"attachments"`
	Reactions              []SpaceMessageReaction `json:"reactions"`
	ReplyToMessageID       string                 `json:"reply_to_message_id,omitempty"`
	ReplyToSenderUserID    string                 `json:"reply_to_sender_user_id,omitempty"`
	Forwarded              *ForwardedMessage      `json:"forwarded,omitempty"`
	Poll                   *SpacePoll             `json:"poll,omitempty"`
	Event                  *SpaceCalendarEvent    `json:"event,omitempty"`
	Silent                 bool                   `json:"silent,omitempty"`
	ReplyNotify            bool                   `json:"reply_notify"`
	ThreadRootID           string                 `json:"thread_root_id,omitempty"`
	ReplyCount             int                    `json:"reply_count,omitempty"`
	LastReplyAt            *time.Time             `json:"last_reply_at,omitempty"`
	EditedAt               *time.Time             `json:"edited_at,omitempty"`
	CreatedAt              time.Time              `json:"created_at"`
}

type ForwardedMessage struct {
	MessageID        string     `json:"message_id,omitempty"`
	ConversationID   string     `json:"conversation_id,omitempty"`
	ChannelName      string     `json:"channel_name,omitempty"`
	SenderName       string     `json:"sender_name"`
	Preview          string     `json:"preview"`
	CreatedAt        *time.Time `json:"created_at,omitempty"`
	SourceAccessible bool       `json:"source_accessible"`
}

type SpaceMessageSender struct {
	Kind             string             `json:"kind"`
	UserID           string             `json:"user_id,omitempty"`
	DisplayName      string             `json:"display_name"`
	AvatarVersion    int64              `json:"avatar_version,omitempty"`
	AvatarDecoration avatars.Decoration `json:"avatar_decoration"`
}

type SpaceMessageReaction struct {
	Emoji       string `json:"emoji"`
	Count       int    `json:"count"`
	ReactedByMe bool   `json:"reacted_by_me,omitempty"`
}

type SpaceEvent struct {
	ID          int64           `json:"id"`
	SpaceID     string          `json:"space_id"`
	EventType   string          `json:"type"`
	ActorUserID string          `json:"actor_user_id,omitempty"`
	EntityID    string          `json:"entity_id,omitempty"`
	Payload     json.RawMessage `json:"payload"`
	CreatedAt   time.Time       `json:"created_at"`
}

func (db *Database) SpaceTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), fn)
}

const maxSpaceNameRunes = 64

func normalizeSpaceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) < 1 || len([]rune(name)) > maxSpaceNameRunes {
		return "", ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return "", ErrContentNotAllowed
	}
	return name, nil
}

func requireSpaceMemberTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT m.role FROM space_members m JOIN spaces s ON s.id=m.space_id
		WHERE m.space_id=$1 AND m.user_id=$2 AND s.lifecycle_state='active'
		  AND (NOT s.require_second_factor OR EXISTS(SELECT 1 FROM account_second_factors f WHERE f.user_id=m.user_id AND f.confirmed_at IS NOT NULL))`,
		spaceID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSpaceForbidden
	}
	return role, err
}
