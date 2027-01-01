package db

import (
	"context"
	"database/sql"
)

func (db *Database) FireDueMessageReminders(ctx context.Context) (int, error) {
	fired := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT r.id,r.space_id,COALESCE(r.conversation_id,''),r.message_id,r.user_id,r.note,
			COALESCE(u.username,''),m.content::text,COALESCE(m.thread_root_id,'')
			FROM space_message_reminders r
			JOIN space_messages m ON m.id=r.message_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE r.fired_at IS NULL AND r.remind_at<=NOW()
			ORDER BY r.remind_at ASC LIMIT 50`)
		if err != nil {
			return err
		}
		type dueRem struct {
			id, spaceID, convID, msgID, userID, note, senderName, preview, rootID string
		}
		list := []dueRem{}
		for rows.Next() {
			var d dueRem
			var raw string
			if err := rows.Scan(&d.id, &d.spaceID, &d.convID, &d.msgID, &d.userID, &d.note, &d.senderName, &raw, &d.rootID); err != nil {
				rows.Close()
				return err
			}
			d.preview = spaceSearchMessageText(raw)
			list = append(list, d)
		}
		rows.Close()
		for _, d := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE space_message_reminders SET fired_at=NOW() WHERE id=$1`, d.id); err != nil {
				return err
			}
			// Verify user still has read access before notifying!
			if err := threadAccessTx(ctx, tx, d.userID, d.spaceID, d.convID); err != nil {
				continue
			}
			rootCheck := d.rootID
			if rootCheck == "" {
				rootCheck = d.msgID
			}
			if err := canViewThreadTx(ctx, tx, d.userID, d.spaceID, d.convID, rootCheck); err != nil {
				continue
			}
			_, _ = recordSpaceEventTx(ctx, tx, d.spaceID, d.userID, "read.reminder_fired", d.id, map[string]any{
				"reminder_id":     d.id,
				"space_id":        d.spaceID,
				"conversation_id": d.convID,
				"message_id":      d.msgID,
				"sender_name":     d.senderName,
				"preview":         d.preview,
				"note":            d.note,
			})
			fired++
		}
		return nil
	})
	return fired, err
}
