package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
)

const (
	maxPagesShown = 200
	// A list of pages has their text in it, so it also ends when it gets this long.
	maxPagesShownBytes = 8 << 20
)

var ErrNotYoursToRestore = errors.New("an agent can only restore what it deleted itself")

// ListWindow is a part of a long list: so many of the newest, after some that were seen already.
type ListWindow struct{ Limit, Offset int }

func (w ListWindow) within(most int) ListWindow {
	if w.Limit <= 0 || w.Limit > most {
		w.Limit = most
	}
	w.Offset = max(w.Offset, 0)
	return w
}

// ListPages lists someone's newest pages, and whether there are more.
func (db *Database) ListPages(ctx context.Context, userID, botID string, includeTrashed bool, window ListWindow) ([]OwnerPage, bool, error) {
	window = window.within(maxPagesShown)
	out, more, size := []OwnerPage{}, false, 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			p, err := scanOwnerPage(rows)
			if err != nil {
				return err
			}
			size += len(p.Body)
			if more = more || len(out) == window.Limit || (len(out) > 0 && size > maxPagesShownBytes); !more {
				out = append(out, *p)
			}
			return nil
		}, `SELECT `+ownerPageColumns+` FROM owner_pages
			WHERE owner_user_id = $1 AND ($2 = '' OR bot_id = $2) AND ($3 = true OR trashed_at IS NULL)
			ORDER BY updated_at DESC, id ASC LIMIT $4 OFFSET $5`, userID, strings.TrimSpace(botID), includeTrashed, window.Limit+1, window.Offset)
	})
	return out, more, err
}

// TrashPage puts a page in the trash and remembers which agent did, if one did.
func (db *Database) TrashPage(ctx context.Context, userID, pageID string) error {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE owner_pages SET
			trashed_by = CASE WHEN trashed_at IS NULL OR $3 = '' THEN $3 ELSE trashed_by END, trashed_at = COALESCE(trashed_at, now()),
			revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2`, pageID, userID, agentKey(ctx))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID})
	})
}

// RestorePage takes a page back out of the trash. An agent can only take back what it put there itself.
func (db *Database) RestorePage(ctx context.Context, userID, pageID string) (*OwnerPage, error) {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var trashed bool
		var trashedBy string
		err := tx.QueryRowContext(ctx, `SELECT trashed_at IS NOT NULL, trashed_by FROM owner_pages
			WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, pageID, userID).Scan(&trashed, &trashedBy)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if by := agentKey(ctx); trashed && by != "" && by != trashedBy {
			return ErrNotYoursToRestore
		}
		out, err = scanOwnerPage(tx.QueryRowContext(ctx, `UPDATE owner_pages
			SET trashed_at = NULL, trashed_by = '', revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerPageColumns, pageID, userID))
		return cmp.Or(err, notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID}))
	})
	return out, err
}
