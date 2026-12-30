package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"
)

// TendSharedWorkspaces moves every queue on that has something in it, also when no computer asks.
func (db *Database) TendSharedWorkspaces(ctx context.Context) error {
	waiting := [][2]string{}
	if err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var one [2]string
			err := rows.Scan(&one[0], &one[1])
			waiting = append(waiting, one)
			return err
		}, `SELECT DISTINCT w.space_id,w.id FROM space_shared_workspaces w JOIN space_shared_turns t ON t.workspace_id=w.id
			WHERE (t.state='running' AND t.claimed_until<now()) OR (t.state='queued' AND w.state='active' AND w.archived_at IS NULL)`)
	}); err != nil {
		return err
	}
	var errs []error
	for _, one := range waiting {
		errs = append(errs, db.serviceTx(ctx, func(tx *sql.Tx) error {
			held, err := holdSharedTx(ctx, tx, one[0], one[1])
			if errors.Is(err, ErrSpaceNotFound) {
				return nil
			}
			if err == nil {
				_, err = held.tendTx(ctx, tx)
			}
			return err
		}))
	}
	return errors.Join(errs...)
}

// AskShared puts a message at the end of the queue. It runs on its sender's own computer.
func (db *Database) AskShared(ctx context.Context, userID, spaceID, workspaceID, id, chatID, text string) (*SharedTurn, error) {
	return db.AskSharedTurn(ctx, userID, spaceID, workspaceID, SharedAskInput{
		ID:     id,
		ChatID: chatID,
		Text:   text,
	})
}

// AskSharedTurn puts a message (with optional Space attachment IDs and reply target) at the end of the queue.
func (db *Database) AskSharedTurn(ctx context.Context, userID, spaceID, workspaceID string, in SharedAskInput) (*SharedTurn, error) {
	if !sharedIDPattern.MatchString(in.ID) || strings.TrimSpace(in.Text) == "" || len(in.Text) > maxSharedMessage || strings.ContainsRune(in.Text, 0) {
		return nil, ErrSpaceInvalid
	}
	replyTo := strings.TrimSpace(in.ReplyToTurnID)
	if replyTo != "" && (!sharedIDPattern.MatchString(replyTo) || replyTo == in.ID) {
		return nil, ErrSpaceInvalid
	}
	attachmentIDs := uniqueSharedAttachmentIDs(in.AttachmentIDs)
	if len(attachmentIDs) > maxSharedTurnAttachments {
		return nil, ErrSpaceInvalid
	}
	for _, aid := range attachmentIDs {
		if !sharedIDPattern.MatchString(aid) {
			return nil, ErrSpaceInvalid
		}
	}
	var out SharedTurn
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		known, err := scanSharedTurn(tx.QueryRowContext(ctx, sharedTurnSQL+` WHERE t.id=$1 AND t.workspace_id=$2 AND t.user_id=$3`, in.ID, w.ID, userID))
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			out = known
			return err
		}
		deviceID, err := w.readyTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if waiting, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_turns WHERE workspace_id=$1 AND state='queued'`, w.ID); err != nil {
			return err
		} else if waiting >= maxSharedQueue {
			return ErrSharedQueueFull
		}
		if chats, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_chats WHERE id=$1 AND workspace_id=$2`, in.ChatID, w.ID); err != nil {
			return err
		} else if chats == 0 {
			return ErrSpaceNotFound
		}
		var replyArg any
		if replyTo != "" {
			if found, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_turns WHERE id=$1 AND workspace_id=$2 AND chat_id=$3`, replyTo, w.ID, in.ChatID); err != nil {
				return err
			} else if found == 0 {
				return ErrSpaceInvalid
			}
			replyArg = replyTo
		}
		attachmentsJSON := "[]"
		if len(attachmentIDs) > 0 {
			resolved, err := resolveSharedAttachmentsTx(ctx, tx, spaceID, userID, attachmentIDs)
			if err != nil {
				return err
			}
			raw, err := json.Marshal(resolved)
			if err != nil {
				return err
			}
			attachmentsJSON = string(raw)
		}
		if err := insertedTx(ctx, tx, `INSERT INTO space_shared_turns(id,workspace_id,chat_id,user_id,device_id,engine_id,body,attachments,reply_to_turn_id,position)
			SELECT $1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,COALESCE(max(position),0)+1 FROM space_shared_turns WHERE workspace_id=$2 ON CONFLICT DO NOTHING`,
			in.ID, w.ID, in.ChatID, userID, deviceID, w.EngineID, in.Text, attachmentsJSON, replyArg); err != nil {
			return err
		}
		if len(attachmentIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET shared_turn_id=$1
				WHERE id=ANY($2) AND space_id=$3 AND uploader_user_id=$4 AND message_id IS NULL AND task_id IS NULL AND shared_turn_id IS NULL`,
				in.ID, pq.Array(attachmentIDs), spaceID, userID); err != nil {
				return err
			}
		}
		if err := w.tellTurnTx(ctx, tx, userID, in.ID); err != nil {
			return err
		}
		out, err = scanSharedTurn(tx.QueryRowContext(ctx, sharedTurnSQL+` WHERE t.id=$1`, in.ID))
		return err
	})
	return &out, err
}

func uniqueSharedAttachmentIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func resolveSharedAttachmentsTx(ctx context.Context, tx *sql.Tx, spaceID, userID string, attachmentIDs []string) ([]SharedTurnAttachment, error) {
	byID := make(map[string]SharedTurnAttachment, len(attachmentIDs))
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item SharedTurnAttachment
		if err := rows.Scan(&item.ID, &item.Name, &item.MIME, &item.Size); err != nil {
			return err
		}
		byID[item.ID] = item
		return nil
	}, `SELECT a.id,a.display_name,COALESCE(b.server_detected_mime_type,''),b.byte_size
		FROM space_message_attachments a
		JOIN library_files f ON f.id=a.file_id
		JOIN library_blobs b ON b.id=f.blob_id
		WHERE a.id=ANY($1) AND a.space_id=$2 AND a.uploader_user_id=$3
		  AND a.message_id IS NULL AND a.task_id IS NULL AND a.shared_turn_id IS NULL
		  AND a.lifecycle_state='ready' AND f.lifecycle_state='ready' AND b.lifecycle_state='ready'`,
		pq.Array(attachmentIDs), spaceID, userID)
	if err != nil {
		return nil, err
	}
	if len(byID) != len(attachmentIDs) {
		return nil, ErrSpaceInvalid
	}
	ordered := make([]SharedTurnAttachment, 0, len(attachmentIDs))
	for _, aid := range attachmentIDs {
		ordered = append(ordered, byID[aid])
	}
	return ordered, nil
}

// OrderSharedQueue puts what waits in a new order. A message sent meanwhile keeps its place at the end.
func (db *Database) OrderSharedQueue(ctx context.Context, userID, spaceID, workspaceID string, turnIDs []string) error {
	return db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.joinedTx(ctx, tx, userID); err != nil {
			return err
		}
		waiting, err := idsTx(ctx, tx, `SELECT id FROM space_shared_turns WHERE workspace_id=$1 AND state='queued' ORDER BY position,id`, w.ID)
		if err != nil || len(waiting) == 0 {
			return err
		}
		order := []string{}
		for _, id := range append(slices.Clone(turnIDs), waiting...) {
			if slices.Contains(waiting, id) && !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns t SET position=n.first+o.at-1,first_since=NULL,away_since=NULL
			FROM unnest($2::text[]) WITH ORDINALITY AS o(id,at),
				(SELECT min(position) AS first FROM space_shared_turns WHERE workspace_id=$1 AND state='queued') n
			WHERE t.id=o.id`, w.ID, pq.Array(order)); err != nil {
			return err
		}
		return w.tellTx(ctx, tx, userID, sharedNote{})
	})
}

// CancelShared takes a message out of the queue, or asks the computer that runs it to stop. That one still saves what it did.
func (db *Database) CancelShared(ctx context.Context, userID, spaceID, workspaceID, turnID string) error {
	return db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var state, sender string
		err := tx.QueryRowContext(ctx, `SELECT state,COALESCE(user_id,'') FROM space_shared_turns WHERE id=$1 AND workspace_id=$2`, turnID, w.ID).Scan(&state, &sender)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if sender != userID {
			if err := w.joinedTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		switch state {
		case "queued":
			_, err = tx.ExecContext(ctx, `UPDATE space_shared_turns SET state='canceled',canceled_by=$2,finished_at=now() WHERE id=$1`, turnID, userID)
		case "running":
			_, err = tx.ExecContext(ctx, `UPDATE space_shared_turns SET stop_asked=true,canceled_by=COALESCE(canceled_by,$2) WHERE id=$1`, turnID, userID)
		default:
			return nil
		}
		if err != nil {
			return err
		}
		return w.tellTurnTx(ctx, tx, userID, turnID)
	})
}
