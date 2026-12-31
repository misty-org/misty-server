package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

var customEmojiNameRe = regexp.MustCompile(`^[a-z0-9_]{2,32}$`)

type SpaceCustomEmoji struct {
	ID              string    `json:"id"`
	SpaceID         string    `json:"space_id"`
	Name            string    `json:"name"`
	Animated        bool      `json:"animated"`
	MIMEType        string    `json:"mime_type"`
	CreatedByUserID string    `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type SpaceSticker struct {
	ID              string    `json:"id"`
	SpaceID         string    `json:"space_id"`
	Name            string    `json:"name"`
	Tags            string    `json:"tags,omitempty"`
	Animated        bool      `json:"animated"`
	MIMEType        string    `json:"mime_type"`
	CreatedByUserID string    `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type ExpressionObjectRef struct {
	ObjectKey string
	MIMEType  string
}

func requireEmojiManagerTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionEmojiManage) {
		return ErrSpaceForbidden
	}
	return nil
}

func (db *Database) SpaceCustomEmojiList(ctx context.Context, userID, spaceID string) ([]SpaceCustomEmoji, error) {
	out := []SpaceCustomEmoji{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,name,animated,mime_type,COALESCE(created_by_user_id,''),created_at
			FROM space_custom_emoji WHERE space_id=$1 ORDER BY name ASC`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e SpaceCustomEmoji
			if err := rows.Scan(&e.ID, &e.SpaceID, &e.Name, &e.Animated, &e.MIMEType, &e.CreatedByUserID, &e.CreatedAt); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CreateSpaceCustomEmoji(ctx context.Context, userID, spaceID, id, name, mimeType, objectKey string, animated bool) (*SpaceCustomEmoji, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !customEmojiNameRe.MatchString(name) {
		return nil, ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return nil, ErrContentNotAllowed
	}
	out := &SpaceCustomEmoji{
		ID:              id,
		SpaceID:         spaceID,
		Name:            name,
		Animated:        animated,
		MIMEType:        mimeType,
		CreatedByUserID: userID,
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireEmojiManagerTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_custom_emoji WHERE space_id=$1 AND animated=$2`, spaceID, animated).Scan(&count); err != nil {
			return err
		}
		if count >= 50 {
			return ErrSpaceLimit
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_custom_emoji(id,space_id,name,animated,mime_type,object_key,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING created_at`,
			id, spaceID, name, animated, mimeType, objectKey, userID).Scan(&out.CreatedAt); err != nil {
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Code == "23505" {
				return ErrSpaceConflict
			}
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "emoji.created", id, out)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceCustomEmoji(ctx context.Context, userID, spaceID, emojiID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireEmojiManagerTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_custom_emoji WHERE id=$1 AND space_id=$2`, emojiID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "emoji.deleted", emojiID, map[string]any{"id": emojiID})
		return err
	})
}

func (db *Database) SpaceCustomEmojiObjectRef(ctx context.Context, userID, spaceID, emojiID string) (ExpressionObjectRef, error) {
	var ref ExpressionObjectRef
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT object_key,mime_type FROM space_custom_emoji WHERE id=$1 AND space_id=$2`, emojiID, spaceID).
			Scan(&ref.ObjectKey, &ref.MIMEType)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return ref, err
}

func (db *Database) SpaceStickersList(ctx context.Context, userID, spaceID string) ([]SpaceSticker, error) {
	out := []SpaceSticker{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,name,tags,animated,mime_type,COALESCE(created_by_user_id,''),created_at
			FROM space_stickers WHERE space_id=$1 ORDER BY name ASC`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st SpaceSticker
			if err := rows.Scan(&st.ID, &st.SpaceID, &st.Name, &st.Tags, &st.Animated, &st.MIMEType, &st.CreatedByUserID, &st.CreatedAt); err != nil {
				return err
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CreateSpaceSticker(ctx context.Context, userID, spaceID, id, name, tags, mimeType, objectKey string, animated bool) (*SpaceSticker, error) {
	name = strings.TrimSpace(name)
	tags = strings.TrimSpace(tags)
	if utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 48 || utf8.RuneCountInString(tags) > 120 {
		return nil, ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return nil, ErrContentNotAllowed
	}
	out := &SpaceSticker{
		ID:              id,
		SpaceID:         spaceID,
		Name:            name,
		Tags:            tags,
		Animated:        animated,
		MIMEType:        mimeType,
		CreatedByUserID: userID,
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireEmojiManagerTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_stickers WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= 30 {
			return ErrSpaceLimit
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_stickers(id,space_id,name,tags,animated,mime_type,object_key,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`,
			id, spaceID, name, tags, animated, mimeType, objectKey, userID).Scan(&out.CreatedAt); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "sticker.created", id, out)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceSticker(ctx context.Context, userID, spaceID, stickerID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireEmojiManagerTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_stickers WHERE id=$1 AND space_id=$2`, stickerID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "sticker.deleted", stickerID, map[string]any{"id": stickerID})
		return err
	})
}

func (db *Database) SpaceStickerObjectRef(ctx context.Context, userID, spaceID, stickerID string) (ExpressionObjectRef, error) {
	var ref ExpressionObjectRef
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT object_key,mime_type FROM space_stickers WHERE id=$1 AND space_id=$2`, stickerID, spaceID).
			Scan(&ref.ObjectKey, &ref.MIMEType)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return ref, err
}

func (db *Database) UserEmojiFavorites(ctx context.Context, userID string) ([]string, error) {
	out := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var favs pq.StringArray
		err := tx.QueryRowContext(ctx, `SELECT favorites FROM user_emoji_favorites WHERE user_id=$1`, userID).Scan(&favs)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = []string(favs)
		return nil
	})
	return out, err
}

func (db *Database) SetUserEmojiFavorites(ctx context.Context, userID string, favorites []string) ([]string, error) {
	clean := make([]string, 0, len(favorites))
	seen := map[string]bool{}
	for _, item := range favorites {
		item = strings.TrimSpace(item)
		if item == "" || len(item) > 48 || seen[item] {
			continue
		}
		seen[item] = true
		clean = append(clean, item)
		if len(clean) >= 64 {
			break
		}
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO user_emoji_favorites(user_id,favorites,updated_at)
			VALUES($1,$2,NOW())
			ON CONFLICT (user_id) DO UPDATE SET favorites=EXCLUDED.favorites,updated_at=NOW()`, userID, pq.Array(clean))
		return err
	})
	return clean, err
}
