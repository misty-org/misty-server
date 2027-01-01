package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/misty-org/misty-server/internal/spaces"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

func (db *Database) TransferSpaceOwnership(ctx context.Context, ownerID, spaceID, memberID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:owner:"+memberID); err != nil {
			return err
		}
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, ownerID, spaces.PermissionSpaceTransfer); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM spaces WHERE id=$1 FOR UPDATE`, spaceID); err != nil {
			return err
		}
		var role string
		if err := tx.QueryRowContext(ctx, `SELECT role FROM space_members WHERE space_id=$1 AND user_id=$2 FOR UPDATE`, spaceID, memberID).Scan(&role); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if role != "member" {
			return ErrSpaceInvalid
		}
		var activeReservations int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_library_uploads WHERE space_id=$1 AND `+uploadUnderWaySQL, spaceID).Scan(&activeReservations); err != nil {
			return err
		}
		if activeReservations > 0 {
			return ErrSpaceConflict
		}
		if err := requireSpaceTransferSharingRoomTx(ctx, tx, memberID, spaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET role='member' WHERE space_id=$1 AND user_id=$2`, spaceID, ownerID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET role='owner' WHERE space_id=$1 AND user_id=$2`, spaceID, memberID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET owner_user_id=$1,updated_at=NOW() WHERE id=$2`, memberID, spaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, ownerID, "owner.transferred", memberID, map[string]any{}); err != nil {
			return err
		}
		return notifyCollabAccessTx(ctx, tx, spaceID)
	})
}

func ValidateMessage(content []MessageSpan, artifactIDs []string) error {
	return validateMessageWithReferences(content, len(artifactIDs))
}

func requireSpaceMessageWriteTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesRead); err != nil {
		return err
	}
	return requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesWrite)
}

func validateMessageWithReferences(content []MessageSpan, referenceCount int) error {
	if referenceCount > MaxMessageFiles || len(content) == 0 && referenceCount == 0 {
		return ErrSpaceInvalid
	}
	chars := 0
	for _, span := range content {
		switch span.Type {
		case "text":
			chars += len([]rune(span.Text))
		case "mention":
			named := 0
			for _, id := range []string{span.UserID, span.RoleID} {
				if id != "" {
					named++
				}
			}
			if named == 0 && isBroadcastMentionLabel(span.Label) {
				chars += len([]rune(span.Label))
			} else if named != 1 {
				return ErrSpaceInvalid
			} else {
				chars += len([]rune(span.Label))
			}
		case "link":
			if strings.TrimSpace(span.Label) == "" || !strings.HasPrefix(span.URL, "/spaces/") {
				return ErrSpaceInvalid
			}
			chars += len([]rune(span.Label))
		default:
			return ErrSpaceInvalid
		}
	}
	if chars > MaxMessageChars || chars < 1 && referenceCount == 0 {
		return ErrSpaceInvalid
	}
	return requireAllowedWords(content)
}

func requireAllowedWords(content []MessageSpan) error {
	var whole strings.Builder
	for _, span := range content {
		text := span.Text + span.Label
		if !wordfilter.Allows(text) {
			return ErrContentNotAllowed
		}
		whole.WriteString(text)
	}
	if !wordfilter.Allows(whole.String()) {
		return ErrContentNotAllowed
	}
	return nil
}

func (db *Database) CreateSpaceMessageWithReferencesAndClientNonce(ctx context.Context, userID, spaceID string, content []MessageSpan, artifactIDs, attachmentIDs []string, replyToMessageID, clientNonce string, opts ...MessageSendOptions) (*SpaceMessage, []string, error) {
	return db.createSpaceMessageWithReferences(ctx, userID, spaceID, "", content, artifactIDs, attachmentIDs, replyToMessageID, "", clientNonce, opts...)
}

func (db *Database) CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx context.Context, userID, spaceID, conversationID string, content []MessageSpan, artifactIDs, attachmentIDs []string, replyToMessageID, clientNonce string, opts ...MessageSendOptions) (*SpaceMessage, []string, error) {
	return db.createSpaceMessageWithReferences(ctx, userID, spaceID, conversationID, content, artifactIDs, attachmentIDs, replyToMessageID, "", clientNonce, opts...)
}

func (db *Database) CreateSpaceThreadReplyWithClientNonce(ctx context.Context, userID, spaceID, conversationID string, content []MessageSpan, artifactIDs, attachmentIDs []string, threadRootID, clientNonce string, opts ...MessageSendOptions) (*SpaceMessage, []string, error) {
	return db.createSpaceMessageWithReferences(ctx, userID, spaceID, conversationID, content, artifactIDs, attachmentIDs, "", threadRootID, clientNonce, opts...)
}
