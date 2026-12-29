package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode"
)

const SpaceSearchMaxQuery = 500

const spaceSearchMaxWords = 32

func spaceSearchQuery(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	terms := make([]string, 0, min(len(words), spaceSearchMaxWords))
	for _, word := range words[:min(len(words), spaceSearchMaxWords)] {
		terms = append(terms, "'"+word+"':*")
	}
	return strings.Join(terms, " & ")
}

func spaceMessageVisibleTo(user string) string {
	return `(m.conversation_id IS NULL OR ` + conversationReadableSQL("m.conversation_id", user) + `)`
}

func (db *Database) SearchSpaceMessages(ctx context.Context, userID, spaceID, text string, limit int) ([]SpaceMessage, error) {
	items := []SpaceMessage{}
	query := spaceSearchQuery(text)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesRead); err != nil {
			return err
		}
		if query == "" {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
			LEFT JOIN users u ON u.id=m.sender_user_id
			CROSS JOIN to_tsquery('simple',$2) q
			WHERE m.space_id=$1 AND m.search_tsv @@ q AND `+spaceMessageVisibleTo("$3")+`
			ORDER BY ts_rank_cd(m.search_tsv,q) DESC,m.seq DESC LIMIT $4`, spaceID, query, userID, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceMessage
			if err := scanSpaceMessage(rows, &item); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		channelIDs := make([]string, 0, len(items))
		for index := range items {
			if err := loadSpaceMessageReferencesTx(ctx, tx, &items[index], userID); err != nil {
				return err
			}
			channelIDs = append(channelIDs, items[index].ConversationID)
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "channel", channelIDs)
	})
	return items, err
}

type SpaceSearchHit struct {
	Kind      string
	ID        string
	Title     string
	Text      string
	SpaceID   string
	SpaceName string
}

func (db *Database) SearchSpaces(ctx context.Context, userID, text, spaceID string, limit int) ([]SpaceSearchHit, error) {
	hits := []SpaceSearchHit{}
	query := spaceSearchQuery(text)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if spaceID != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
				return err
			}
		}
		if query == "" {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `
			WITH mine AS (
				SELECT s.id,s.name FROM spaces s JOIN space_members member ON member.space_id=s.id
				WHERE member.user_id=$1 AND s.lifecycle_state='active' AND ($3='' OR s.id=$3)
			)
				SELECT 'message',m.id,CASE WHEN m.conversation_id IS NULL THEN 'Space chat' ELSE COALESCE(NULLIF(c.title,''),'Conversation') END,m.content::text,m.space_id,mine.name
				FROM space_messages m JOIN mine ON mine.id=m.space_id LEFT JOIN space_conversations c ON c.id=m.conversation_id
				CROSS JOIN to_tsquery('simple',$2) q
				WHERE m.search_tsv @@ q AND `+spaceMessageVisibleTo("$1")+`
			ORDER BY ts_rank_cd(m.search_tsv,q) DESC,m.created_at DESC,m.id LIMIT $4`,
			userID, query, spaceID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hit SpaceSearchHit
			if err := rows.Scan(&hit.Kind, &hit.ID, &hit.Title, &hit.Text, &hit.SpaceID, &hit.SpaceName); err != nil {
				return err
			}
			hit.Text = spaceSearchMessageText(hit.Text)
			hits = append(hits, hit)
		}
		return rows.Err()
	})
	return hits, err
}

func spaceSearchMessageText(raw string) string {
	var spans []MessageSpan
	if json.Unmarshal([]byte(raw), &spans) != nil {
		return ""
	}
	var text strings.Builder
	for _, span := range spans {
		switch {
		case span.Text != "":
			text.WriteString(span.Text)
		case span.RoleID != "" && span.Label != "":
			text.WriteString("@" + strings.TrimPrefix(span.Label, "@"))
		case span.Label != "":
			text.WriteString(span.Label)
		}
	}
	return strings.TrimSpace(text.String())
}
