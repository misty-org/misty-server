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

// TestingSeedSpaceNote creates a legacy record for read, search and retention tests.
func (db *Database) TestingSeedSpaceNote(ctx context.Context, owner, spaceID, title string) (*SpaceNote, error) {
	return db.TestingSeedNote(ctx, owner, spaceID, title, SpaceResourceAudience{}, "", "")
}

func (db *Database) TestingSeedNote(ctx context.Context, owner, spaceID, title string, audience SpaceResourceAudience, text, visibility string) (*SpaceNote, error) {
	id := "note_" + uuid.NewString()
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		normalized, err := NormalizeResourceAudience(audience.Kind, audience.ConversationID)
		if err != nil {
			return err
		}
		if err := validateResourceAudienceTx(ctx, tx, owner, spaceID, normalized); err != nil {
			return err
		}
		// Omit visibility for fixtures exercising the Space's default.
		const insert = `INSERT INTO space_notes(id,space_id,creator_user_id,title_projection,
            audience_kind,audience_conversation_id,markdown_projection,plain_text_projection,visibility)
            VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$7,`
		args := []any{id, spaceID, owner, title, normalized.Kind, normalized.ConversationID, text}
		query := insert + "DEFAULT)"
		if visibility != "" {
			query = insert + "$8)"
			args = append(args, visibility)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		return recordNoteEventTx(ctx, tx, spaceID, owner, "note.created", id, nil)
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceNoteByID(ctx, owner, id)
}

func (db *Database) TestingMarkNoteDeleted(ctx context.Context, owner, id string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var spaceID string
		if err := tx.QueryRowContext(ctx, `UPDATE space_notes SET lifecycle_state='deleting' WHERE id=$1 AND creator_user_id=$2 RETURNING space_id`, id, owner).Scan(&spaceID); err != nil {
			return err
		}
		return recordNoteEventTx(ctx, tx, spaceID, owner, "note.deleted", id, nil)
	})
}
