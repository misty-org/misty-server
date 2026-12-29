package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const maxMemoryOffers = 3

// MemoryOffer is a how-to that Misty asks to keep.
type MemoryOffer struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

func addMemoryOfferTx(ctx context.Context, tx *sql.Tx, userID string, change MemoryChange) (bool, error) {
	title, content, reason := clipText(change.Title, 120), strings.TrimSpace(change.Content), clipText(change.Reason, 240)
	if title == "" || content == "" || utf8.RuneCountInString(content) > 4000 {
		return false, ErrMemoryInvalid
	}
	if ContainsMemorySecret(title) || ContainsMemorySecret(content) || ContainsMemorySecret(reason) {
		return false, ErrMemorySecretDetected
	}
	// An answered offer keeps its row, so the same how-to is never offered twice.
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_offers(id,owner_user_id,title,content,reason)
		SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM memory_offers WHERE owner_user_id=$2 AND answered_at IS NULL)<$6 ON CONFLICT DO NOTHING`,
		"offer_"+uuid.NewString(), userID, title, content, reason, maxMemoryOffers)
	return false, err
}

// OfferHowTo asks the person whether to keep a how-to an agent wrote. Nothing is kept until they say so.
func (db *Database) OfferHowTo(ctx context.Context, userID, title, content, reason string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := addMemoryOfferTx(ctx, tx, userID, MemoryChange{Title: title, Content: content, Reason: reason}); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
}

func memoryOffersTx(ctx context.Context, tx *sql.Tx, userID string) ([]MemoryOffer, error) {
	offers := []MemoryOffer{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var offer MemoryOffer
		err := rows.Scan(&offer.ID, &offer.Title, &offer.Content, &offer.Reason, &offer.CreatedAt)
		offers = append(offers, offer)
		return err
	}, `SELECT id,title,content,reason,created_at FROM memory_offers WHERE owner_user_id=$1 AND answered_at IS NULL ORDER BY created_at`, userID)
	return offers, err
}

// AnswerMemoryOffer keeps an offered how-to in the person's own folder of a Space, or lets it go.
func (db *Database) AnswerMemoryOffer(ctx context.Context, userID, offerID, spaceID string, keep bool) (*MemoryFile, error) {
	var offer MemoryOffer
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT id,title,content FROM memory_offers WHERE id=$1 AND owner_user_id=$2 AND answered_at IS NULL`,
			offerID, userID).Scan(&offer.ID, &offer.Title, &offer.Content)
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrMemoryNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var file *MemoryFile
	if keep {
		file, _, err = db.WriteMemoryFile(ctx, userID, WriteMemoryFileInput{SpaceID: spaceID, Path: howToPath(offer.Title), Content: offer.Content, Origin: "agent"})
		if err != nil {
			return file, err
		}
	}
	return file, db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE memory_offers SET answered_at=now() WHERE id=$1 AND owner_user_id=$2`, offerID, userID)
		return cmp.Or(err, tellMemoryTx(ctx, tx, userID))
	})
}

func howToPath(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	name := strings.Join(words, "-")
	if len(name) > 60 {
		name = strings.TrimRight(name[:60], "-")
	}
	return memoryHowToFolder + cmp.Or(name, "how-to") + ".md"
}
