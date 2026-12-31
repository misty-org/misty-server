package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SpaceDMPrivacy struct {
	DMPolicy      string `json:"dm_policy"`
	MinMemberDays int    `json:"dm_min_member_days"`
}

func checkPeerDMPrivacyTx(ctx context.Context, tx *sql.Tx, spaceID, senderID, peerID string) error {
	var policy string
	var minDays int
	if err := tx.QueryRowContext(ctx, `SELECT dm_policy,dm_min_member_days FROM space_members WHERE space_id=$1 AND user_id=$2`,
		spaceID, peerID).Scan(&policy, &minDays); err != nil {
		return err
	}
	switch policy {
	case "none":
		return ErrSpaceForbidden
	case "shared_role":
		var shares bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM space_member_roles a
			JOIN space_member_roles b ON b.space_id=a.space_id AND b.role_id=a.role_id
			JOIN space_roles r ON r.id=a.role_id AND NOT r.is_default
			WHERE a.space_id=$1 AND a.user_id=$2 AND b.user_id=$3
		)`, spaceID, senderID, peerID).Scan(&shares); err != nil {
			return err
		}
		if !shares {
			return ErrSpaceForbidden
		}
	}
	if minDays > 0 {
		var joinedAt time.Time
		if err := tx.QueryRowContext(ctx, `SELECT joined_at FROM space_members WHERE space_id=$1 AND user_id=$2`,
			spaceID, senderID).Scan(&joinedAt); err != nil {
			return err
		}
		if time.Since(joinedAt) < time.Duration(minDays)*24*time.Hour {
			return ErrSpaceForbidden
		}
	}
	return nil
}

func (db *Database) GetMySpaceDMPrivacy(ctx context.Context, userID, spaceID string) (SpaceDMPrivacy, error) {
	out := SpaceDMPrivacy{DMPolicy: "everyone"}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT dm_policy,dm_min_member_days FROM space_members WHERE space_id=$1 AND user_id=$2`,
			spaceID, userID).Scan(&out.DMPolicy, &out.MinMemberDays)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceForbidden
		}
		return err
	})
	return out, err
}

func (db *Database) SetMySpaceDMPrivacy(ctx context.Context, userID, spaceID string, input SpaceDMPrivacy) (SpaceDMPrivacy, error) {
	switch input.DMPolicy {
	case "everyone", "shared_role", "none":
	default:
		return SpaceDMPrivacy{}, ErrSpaceInvalid
	}
	if input.MinMemberDays < 0 || input.MinMemberDays > 365 {
		return SpaceDMPrivacy{}, ErrSpaceInvalid
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE space_members SET dm_policy=$3,dm_min_member_days=$4 WHERE space_id=$1 AND user_id=$2`,
			spaceID, userID, input.DMPolicy, input.MinMemberDays)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceForbidden
		}
		return nil
	})
	return input, err
}

func (db *Database) GroupConversationAvatarReference(ctx context.Context, userID, spaceID, conversationID string) (UserAvatarReference, error) {
	var ref UserAvatarReference
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceConversationMemberTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT avatar_version,COALESCE(avatar_object_key,'group-avatars/'||id)
			FROM space_conversations WHERE id=$1 AND space_id=$2 AND audience='group'`,
			conversationID, spaceID).Scan(&ref.Version, &ref.ObjectKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return ref, err
}

func (db *Database) BumpGroupConversationAvatar(ctx context.Context, userID, spaceID, conversationID, objectKey string) (int64, error) {
	var version int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `UPDATE space_conversations
			SET avatar_version=GREATEST(avatar_version+1,(EXTRACT(EPOCH FROM clock_timestamp())*1000)::bigint),
			    avatar_object_key=$3,updated_at=NOW()
			WHERE id=$1 AND space_id=$2 AND audience='group'
			RETURNING avatar_version`, conversationID, spaceID, objectKey).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		return recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID)
	})
	return version, err
}

func (db *Database) RemoveGroupConversationAvatar(ctx context.Context, userID, spaceID, conversationID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_conversations
			SET avatar_version=0,avatar_object_key=NULL,updated_at=NOW()
			WHERE id=$1 AND space_id=$2 AND audience='group'`, conversationID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		return recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID)
	})
}
