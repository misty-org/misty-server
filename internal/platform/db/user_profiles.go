package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/wordfilter"
)

type UserProfilePatch struct {
	DisplayName   *string `json:"display_name"`
	AboutMe       *string `json:"about_me"`
	Pronouns      *string `json:"pronouns"`
	ShareActivity *bool   `json:"share_activity"`
}

type UserProfile struct {
	DisplayName   string `json:"display_name"`
	AboutMe       string `json:"about_me"`
	Pronouns      string `json:"pronouns"`
	ShareActivity bool   `json:"share_activity"`
}

func cleanProfileLine(value string, maxRunes int, multiline bool) (string, error) {
	trimmed := strings.TrimSpace(value)
	if utf8.RuneCountInString(trimmed) > maxRunes {
		return "", ErrSpaceInvalid
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t')) {
			return "", ErrSpaceInvalid
		}
	}
	return trimmed, nil
}

func (db *Database) UpdateUserProfile(ctx context.Context, userID string, patch UserProfilePatch) (*UserProfile, error) {
	out := &UserProfile{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(display_name,''),COALESCE(about_me,''),COALESCE(pronouns,''),share_activity FROM users WHERE id=$1 AND lifecycle_state='active'`, userID).
			Scan(&out.DisplayName, &out.AboutMe, &out.Pronouns, &out.ShareActivity); errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		} else if err != nil {
			return err
		}
		if patch.DisplayName != nil {
			clean, err := cleanProfileLine(*patch.DisplayName, 64, false)
			if err != nil {
				return err
			}
			if clean != "" && !wordfilter.Allows(clean) {
				return ErrContentNotAllowed
			}
			out.DisplayName = clean
		}
		if patch.AboutMe != nil {
			clean, err := cleanProfileLine(*patch.AboutMe, 300, true)
			if err != nil {
				return err
			}
			out.AboutMe = clean
		}
		if patch.Pronouns != nil {
			clean, err := cleanProfileLine(*patch.Pronouns, 40, false)
			if err != nil {
				return err
			}
			out.Pronouns = clean
		}
		if patch.ShareActivity != nil {
			out.ShareActivity = *patch.ShareActivity
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET display_name=$2,about_me=$3,pronouns=$4,share_activity=$5,
			activity_label=CASE WHEN $5 THEN activity_label ELSE '' END WHERE id=$1`,
			userID, out.DisplayName, out.AboutMe, out.Pronouns, out.ShareActivity)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) SetUserActivity(ctx context.Context, userID, activity string) (string, error) {
	activity = strings.TrimSpace(activity)
	switch activity {
	case "", "In a call", "Working in Build":
	default:
		return "", ErrSpaceInvalid
	}
	var saved string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var share bool
		if err := tx.QueryRowContext(ctx, `SELECT share_activity FROM users WHERE id=$1`, userID).Scan(&share); errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		} else if err != nil {
			return err
		}
		if !share {
			activity = ""
		}
		saved = activity
		_, err := tx.ExecContext(ctx, `UPDATE users SET activity_label=$2 WHERE id=$1`, userID, saved)
		return err
	})
	return saved, err
}

func (db *Database) GetPersonNote(ctx context.Context, ownerID, targetUserID string) (string, error) {
	var note string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT note FROM user_person_notes WHERE owner_user_id=$1 AND target_user_id=$2`, ownerID, targetUserID).Scan(&note)
		if errors.Is(err, sql.ErrNoRows) {
			note = ""
			return nil
		}
		return err
	})
	return note, err
}

func (db *Database) SetPersonNote(ctx context.Context, ownerID, targetUserID, note string) (string, error) {
	clean, err := cleanProfileLine(note, 500, true)
	if err != nil {
		return "", err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if clean == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM user_person_notes WHERE owner_user_id=$1 AND target_user_id=$2`, ownerID, targetUserID)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_person_notes(owner_user_id,target_user_id,note,updated_at)
			VALUES($1,$2,$3,NOW())
			ON CONFLICT (owner_user_id,target_user_id) DO UPDATE SET note=EXCLUDED.note,updated_at=NOW()`, ownerID, targetUserID, clean)
		return err
	})
	return clean, err
}

func (db *Database) UpdateSpaceMemberNickname(ctx context.Context, userID, spaceID, nickname string) (string, error) {
	clean, err := cleanProfileLine(nickname, 64, false)
	if err != nil {
		return "", err
	}
	if clean != "" && !wordfilter.Allows(clean) {
		return "", ErrContentNotAllowed
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := checkAutoModProfileNameTx(ctx, tx, spaceID, userID, clean); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET nickname=$3 WHERE space_id=$1 AND user_id=$2`, spaceID, userID, clean); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.profile_updated", userID, map[string]any{
			"user_id":  userID,
			"nickname": clean,
		})
		return err
	})
	return clean, err
}

func (db *Database) BumpSpaceMemberAvatar(ctx context.Context, userID, spaceID, objectKey string) (int64, error) {
	var version int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_members
			SET space_avatar_version=GREATEST(space_avatar_version+1,(EXTRACT(EPOCH FROM clock_timestamp())*1000)::bigint),
			    space_avatar_object_key=$3
			WHERE space_id=$1 AND user_id=$2 RETURNING space_avatar_version`,
			spaceID, userID, objectKey).Scan(&version); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.profile_updated", userID, map[string]any{
			"user_id":              userID,
			"space_avatar_version": version,
		})
		return err
	})
	return version, err
}

func (db *Database) RemoveSpaceMemberAvatar(ctx context.Context, userID, spaceID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_members SET space_avatar_version=0,space_avatar_object_key=NULL WHERE space_id=$1 AND user_id=$2`, spaceID, userID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.profile_updated", userID, map[string]any{
			"user_id":              userID,
			"space_avatar_version": 0,
		})
		return err
	})
}
