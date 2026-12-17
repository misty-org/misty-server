package db

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// AgentQueueOrder references the observed ends of the span. Claiming the head,
// removing an endpoint, or changing either position invalidates a stale move.
type AgentQueueOrder struct {
	Position            int64  `json:"position"`
	DestinationID       string `json:"destination_id"`
	DestinationPosition int64  `json:"destination_position"`
}

// ReorderAgentQueueEntry rotates a sender's consecutive prompts in place.
// The lease, encrypted bodies, device grants and nonce identities stay intact.
func (db *Database) ReorderAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID string, order AgentQueueOrder) error {
	if mentionThread(threadID) || userID == "" {
		return ErrSpaceForbidden
	}
	if entryID == "" || order.DestinationID == "" || entryID == order.DestinationID || order.Position < 1 ||
		order.DestinationPosition < 1 || order.Position == order.DestinationPosition {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if thread.importing {
			return ErrAgentImporting
		}
		lo, hi := min(order.Position, order.DestinationPosition), max(order.Position, order.DestinationPosition)
		rows, err := tx.QueryContext(ctx, `SELECT id,sender_user_id,position,edit_hold_id IS NOT NULL,workflow_timed FROM space_agent_queue
			WHERE thread_id=$1 AND position BETWEEN $2 AND $3 ORDER BY position FOR UPDATE`, threadID, lo, hi)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		var positions []int64
		for rows.Next() {
			var id, owner string
			var position int64
			var pendingEdit, timed bool
			if err := rows.Scan(&id, &owner, &position, &pendingEdit, &timed); err != nil {
				return err
			}
			if owner != userID || timed {
				return ErrSpaceForbidden
			}
			// Include a just-expired hold until cleanup has reannounced
			// its head. Moving it now could strand the next turn.
			if pendingEdit {
				return ErrAgentThreadBusy
			}
			ids, positions = append(ids, id), append(positions, position)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		from, to := 0, len(ids)-1
		if order.Position > order.DestinationPosition {
			from, to = to, from
		}
		if len(ids) < 2 || ids[from] != entryID || ids[to] != order.DestinationID ||
			positions[from] != order.Position || positions[to] != order.DestinationPosition {
			return ErrAgentRequestStale
		}
		if from == 0 {
			copy(ids, ids[1:])
		} else {
			copy(ids[1:], ids)
		}
		ids[to] = entryID
		// Position is globally unique, checked immediately. Park these rows in
		// fresh serial slots until every original slot is free to reuse.
		if _, err := tx.ExecContext(ctx, `UPDATE space_agent_queue SET position=DEFAULT
			WHERE thread_id=$1 AND sender_user_id=$2 AND position BETWEEN $3 AND $4`, threadID, userID, lo, hi); err != nil {
			return err
		}
		updated, err := tx.ExecContext(ctx, `UPDATE space_agent_queue q SET position=m.position
			FROM unnest($1::text[], $2::bigint[]) AS m(id,position)
			WHERE q.id=m.id AND q.thread_id=$3 AND q.sender_user_id=$4`, pq.Array(ids), pq.Array(positions), threadID, userID)
		if err != nil {
			return err
		}
		if count, err := updated.RowsAffected(); err != nil {
			return err
		} else if count != int64(len(ids)) {
			return ErrAgentRequestStale
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil)
	})
}
