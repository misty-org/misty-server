package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	PermissionAdministrator    = spaces.PermissionAdministrator
	PermissionRolesManage      = spaces.PermissionRolesManage
	PermissionChannelsManage   = spaces.PermissionChannelsManage
	PermissionChannelsArchive  = spaces.PermissionChannelsArchive
	PermissionAuditLogView     = spaces.PermissionAuditLogView
	PermissionAnalyticsView    = spaces.PermissionAnalyticsView
	PermissionEmojiManage      = spaces.PermissionEmojiManage
	PermissionMessagesManage   = spaces.PermissionMessagesManage
	PermissionMembersRemove    = spaces.PermissionMembersRemove
	PermissionMembersBan       = spaces.PermissionMembersBan
	PermissionMembersTimeout   = spaces.PermissionMembersTimeout
	PermissionAgentRulesManage = spaces.PermissionAgentRulesManage
	PermissionSpaceInvite      = spaces.PermissionSpaceInvite
	PermissionSpaceRename      = spaces.PermissionSpaceRename
	PermissionMessagesReact    = spaces.PermissionMessagesReact
	PermissionAttachmentUpload = spaces.PermissionAttachmentUpload
	PermissionMessagesPin      = spaces.PermissionMessagesPin
	PermissionMentionEveryone  = spaces.PermissionMentionEveryone
	PermissionPollsManage      = spaces.PermissionPollsManage
	PermissionThreadsCreate    = spaces.PermissionThreadsCreate
	PermissionThreadsManage    = spaces.PermissionThreadsManage
	PermissionThreadsPrivate   = spaces.PermissionThreadsPrivate
	PermissionVoiceConnect     = spaces.PermissionVoiceConnect
	PermissionVoiceSpeak       = spaces.PermissionVoiceSpeak
	PermissionVoiceVideo       = spaces.PermissionVoiceVideo
	PermissionVoiceScreen      = spaces.PermissionVoiceScreen
	PermissionVoiceMute        = spaces.PermissionVoiceMute
	PermissionVoiceMove        = spaces.PermissionVoiceMove
	PermissionVoiceDeafen      = spaces.PermissionVoiceDeafen

	PermissionDirectStart = spaces.PermissionDirectStart
)

type memberAccess struct {
	userID         string
	owner          bool
	everyoneRoleID string
	roleIDs        []string
	highest        int
	timedOutUntil  *time.Time
	base           spaces.PermissionSet
	space          *spaceAccess
}

func (a *memberAccess) isTimedOut() bool {
	return a != nil && !a.owner && a.timedOutUntil != nil && a.timedOutUntil.After(time.Now().UTC())
}

func memberAccessTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) (*memberAccess, error) {
	if answers := sharedAnswersIn(ctx); answers != nil {
		return answers.memberAccess(ctx, tx, spaceID, userID)
	}
	var version int64
	err := tx.QueryRowContext(ctx, `SELECT access_version FROM spaces s WHERE id=$1 AND lifecycle_state='active'
		AND (NOT require_second_factor OR EXISTS(SELECT 1 FROM account_second_factors f WHERE f.user_id=$2 AND f.confirmed_at IS NOT NULL))`,
		spaceID, userID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceForbidden
	}
	if err != nil {
		return nil, err
	}
	access, err := spaceAccessAtTx(ctx, tx, spaceID, version)
	if err != nil {
		return nil, err
	}
	member, ok := access.member(userID)
	if !ok {
		return nil, ErrSpaceForbidden
	}
	return member, nil
}

func requireSpaceAuthorityTx(ctx context.Context, tx *sql.Tx, spaceID, userID, permission string) error {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	if !access.base.Has(permission) {
		return ErrSpaceForbidden
	}
	return nil
}

func ownerPermissionList() []string { return spaces.OwnerPermissions().List() }

func spacePermissionListTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) ([]string, error) {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil, err
	}
	return access.base.List(), nil
}

func channelPermissionsForTx(ctx context.Context, tx *sql.Tx, access *memberAccess, conversationID string) (spaces.PermissionSet, string, error) {
	channel, ok := access.space.channels[conversationID]
	switch {
	case !ok:
		return nil, "", ErrSpaceForbidden
	case runHides(ctx, access.userID, "channel", conversationID):
		return nil, "", ErrSpaceNotFound
	case rolesApply(channel.audience):
		return access.channelFor(channel), channel.kind, nil
	case !channel.people[access.userID]:
		return nil, "", ErrSpaceNotFound
	}
	permissions, err := privatePermissionsTx(ctx, tx, access, channel)
	return permissions, channel.kind, err
}

func privatePermissionsTx(ctx context.Context, tx *sql.Tx, access *memberAccess, channel channelAccess) (spaces.PermissionSet, error) {
	readOnly := channel.left
	if channel.audience == ChannelAudienceDirect && !channel.left {
		for peerID := range channel.people {
			if peerID == access.userID {
				continue
			}
			blocked, err := blockedEitherWayTx(ctx, tx, access.userID, peerID)
			if err != nil {
				return nil, err
			}
			readOnly = readOnly || blocked
		}
	}
	return spaces.PrivatePermissions(access.base, readOnly || access.isTimedOut()), nil
}

func channelPermissionsTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) (spaces.PermissionSet, string, error) {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return nil, "", err
	}
	return channelPermissionsForTx(ctx, tx, access, conversationID)
}

func requireSpaceChannelPermissionTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, permission string) error {
	if conversationID == "" {
		return requireSpacePermissionTx(ctx, tx, userID, spaceID, permission)
	}
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return ErrSpaceNotFound
	}
	if !permissions.Has(permission) {
		return ErrSpaceForbidden
	}
	return nil
}

func requireSpaceChannelReadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead)
}

func requireSpaceChannelWriteTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	if conversationID == "" {
		return requireSpaceMessageWriteTx(ctx, tx, userID, spaceID)
	}
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesWrite)
}

func requireSpaceChannelReactTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	if conversationID == "" {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesRead); err != nil {
			return err
		}
		return requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesReact)
	}
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesReact)
}

func messagePermissionsTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) (spaces.PermissionSet, error) {
	if conversationID == "" {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return nil, err
		}
		return access.base, nil
	}
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return nil, err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return nil, ErrSpaceNotFound
	}
	return permissions, nil
}

func conversationReadableSQL(conversation, user string) string {
	return "public.misty_can_read_space_conversation(" + conversation + "," + user + ")"
}
