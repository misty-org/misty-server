package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/misty-org/misty-server/internal/spaces"
)

type CallGrant struct {
	Join   bool
	Speak  bool
	Video  bool
	Screen bool
}

func (db *Database) CallGrant(ctx context.Context, userID, room string) (CallGrant, error) {
	spaceID, channelID, ok := voiceRoomParts(room)
	if !ok {
		return CallGrant{}, nil
	}
	var grant CallGrant
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := voiceChannelPermissionsTx(ctx, tx, userID, spaceID, channelID)
		if err != nil {
			return err
		}
		grant = CallGrant{
			Join:  permissions.Has(PermissionVoiceConnect),
			Speak: permissions.Has(PermissionVoiceSpeak), Video: permissions.Has(PermissionVoiceVideo),
			Screen: permissions.Has(PermissionVoiceScreen),
		}
		if !grant.Join {
			grant = CallGrant{}
		}
		return nil
	})
	return grant, err
}

func voiceChannelPermissionsTx(ctx context.Context, tx *sql.Tx, userID, spaceID, channelID string) (spaces.PermissionSet, error) {
	var voice bool
	err := tx.QueryRowContext(ctx, `SELECT kind='voice' OR audience='direct' FROM space_conversations WHERE id=$1 AND space_id=$2`,
		channelID, spaceID).Scan(&voice)
	if errors.Is(err, sql.ErrNoRows) {
		return spaces.PermissionSet{}, nil
	}
	if err != nil || !voice {
		return spaces.PermissionSet{}, err
	}
	readable, err := conversationReadableTx(ctx, tx, userID, spaceID, channelID)
	if err != nil || !readable {
		return spaces.PermissionSet{}, err
	}
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, channelID)
	if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
		return spaces.PermissionSet{}, nil
	}
	return permissions, err
}

func (db *Database) RequireCallModerator(ctx context.Context, actorID, room, targetID string) error {
	spaceID, channelID, ok := voiceRoomParts(room)
	if !ok {
		return ErrSpaceForbidden
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := voiceChannelPermissionsTx(ctx, tx, actorID, spaceID, channelID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionVoiceMute) {
			return ErrSpaceForbidden
		}
		return requireOutrankedMemberTx(ctx, tx, actorID, spaceID, targetID)
	})
}
