package db

import (
	"context"
	"database/sql"
)

// CloseEndedPolls marks polls whose ends_at has passed as closed and emits live update events.
func (db *Database) CloseEndedPolls(ctx context.Context) (int, error) {
	type duePoll struct {
		ID      string
		SpaceID string
	}
	var due []duePoll
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var d duePoll
			if err := rows.Scan(&d.ID, &d.SpaceID); err != nil {
				return err
			}
			due = append(due, d)
			return nil
		}, `SELECT id, space_id FROM space_polls WHERE closed_at IS NULL AND ends_at IS NOT NULL AND ends_at <= NOW() LIMIT 100`)
	})
	if err != nil || len(due) == 0 {
		return 0, err
	}
	closed := 0
	for _, item := range due {
		_ = db.SpaceTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE space_polls SET closed_at=NOW() WHERE id=$1 AND closed_at IS NULL AND ends_at <= NOW()`, item.ID)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				return nil
			}
			updated, threadRootID, err := loadPollByIDTx(ctx, tx, item.SpaceID, item.ID, "")
			if err != nil {
				return err
			}
			payload := map[string]any{
				"conversation_id": updated.ConversationID,
				"message_id":      updated.MessageID,
				"poll":            neutralPollCopy(updated),
			}
			if threadRootID != "" {
				payload["thread_root_id"] = threadRootID
			}
			rootCheck := threadRootID
			if rootCheck == "" {
				rootCheck = updated.MessageID
			}
			if err := recordThreadAwareEventTx(ctx, tx, item.SpaceID, "", rootCheck, "message.poll_updated", updated.MessageID, payload); err != nil {
				return err
			}
			closed++
			return nil
		})
	}
	return closed, nil
}
