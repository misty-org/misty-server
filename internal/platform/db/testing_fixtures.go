package db

import (
	"context"
	"database/sql"
	"strings"

	"github.com/google/uuid"
)

func (db *Database) TestingCreateSpace(ctx context.Context, userID, name string) (*Space, error) {
	result, err := db.CreateSpace(ctx, userID, name, "")
	if err != nil {
		return nil, err
	}
	return &result.Space, nil
}

func (db *Database) TestingInviteToSpace(ctx context.Context, ownerID, spaceID, email string) (*SpaceInvitation, error) {
	return db.InviteToSpaceWithToken(
		ctx, ownerID, spaceID, email, "legacy-"+strings.ReplaceAll(uuid.NewString(), "-", ""),
	)
}

func (db *Database) TestingCreateSpaceMessage(ctx context.Context, userID, spaceID string, content []MessageSpan, artifactIDs []string) (*SpaceMessage, []string, error) {
	return db.TestingCreateSpaceMessageWithReferences(ctx, userID, spaceID, content, artifactIDs, nil, "")
}

func (db *Database) TestingCreateSpaceMessageWithReferences(ctx context.Context, userID, spaceID string, content []MessageSpan, artifactIDs, attachmentIDs []string, replyToMessageID string) (*SpaceMessage, []string, error) {
	return db.CreateSpaceMessageWithReferencesAndClientNonce(ctx, userID, spaceID, content, artifactIDs, attachmentIDs, replyToMessageID, "")
}

func (db *Database) TestingCreateSpaceConversationMessageWithReferences(ctx context.Context, userID, spaceID, conversationID string, content []MessageSpan, artifactIDs, attachmentIDs []string, replyToMessageID string) (*SpaceMessage, []string, error) {
	return db.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, userID, spaceID, conversationID, content, artifactIDs, attachmentIDs, replyToMessageID, "")
}

func (db *Database) ProjectKeyStateForTest(ctx context.Context, projectID string) (int64, bool, error) {
	var minEpoch int64
	var pending bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT min_epoch,rotation_pending FROM project_key_state WHERE project_id=$1`, projectID).Scan(&minEpoch, &pending)
	})
	return minEpoch, pending, err
}
