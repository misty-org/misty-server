// Adapted from Orca's journal-domain-edit-leases.ts and queued-message-edit-leases.ts.
// Copyright (c) 2026 Lovecast Inc., MIT. See NOTICE.
package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"reflect"

	"github.com/google/uuid"
)

// Hash the sealed row rather than exposing a fingerprint of the prompt.
// The server receives the new text only when the author explicitly saves.
func (e *AgentQueueEntry) revision(stored []byte) string {
	// A retarget between listing the queue and requesting the hold also
	// invalidates the editor. Position changes do not change the destination.
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{e.ThreadID, e.ID, e.TargetUserID, e.Target})
	// An explicit self pin and an untargeted entry both have a nil target.
	// Dropping the pin must invalidate the previously reviewed destination.
	if e.Pinned && e.Target == nil {
		h.Write([]byte("self-pin\n"))
	}
	h.Write(stored)
	return hex.EncodeToString(h.Sum(nil))
}

func sameQueueBody(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	// Both inputs have passed cleanAgentBody. Accept reordered object keys
	// without converting integer identifiers to floating point numbers.
	var left, right any
	decode := func(raw []byte, value *any) error {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		return decoder.Decode(value)
	}
	return decode(a, &left) == nil && decode(b, &right) == nil && reflect.DeepEqual(left, right)
}

type AgentQueueEdit struct {
	EditID           string `json:"edit_id"`
	ExpectedRevision string `json:"expected_revision"`
}

func (e AgentQueueEdit) valid() bool {
	id, err := uuid.Parse(e.EditID)
	return err == nil && id != uuid.Nil && id.String() == e.EditID && len(e.ExpectedRevision) == 64
}

func (e AgentQueueEdit) check(entry *AgentQueueEntry) error {
	if e == (AgentQueueEdit{}) {
		// Older clients can still edit entries that are not being edited.
		if entry.activeEdit != "" {
			return ErrAgentThreadBusy
		}
		return nil
	}
	if !e.valid() || e.ExpectedRevision != entry.Revision || entry.activeEdit != e.EditID {
		return ErrAgentRequestStale
	}
	return nil
}

// All edits, renewals, withdrawals and claims take the thread lock first,
// then lock the owned entry. A stale release cannot evict a newer editor.
func (db *Database) AgentQueueEditHold(ctx context.Context, userID, spaceID, conversationID, threadID, entryID, action string, edit AgentQueueEdit) (string, error) {
	if mentionThread(threadID) {
		return "", ErrSpaceForbidden
	}
	if !edit.valid() || (action != "acquire" && action != "renew" && action != "release") {
		return "", ErrSpaceInvalid
	}
	var status string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if action != "release" && !channel.canSend {
			return channel.sendRefused()
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if entry.workflowTimed {
			return ErrSpaceForbidden
		}
		switch {
		case edit.ExpectedRevision != entry.Revision:
			status = "changed"
		case action == "release":
			status = "released"
			result, err := tx.ExecContext(ctx, `UPDATE space_agent_queue SET edit_hold_id=NULL,edit_hold_until=NULL WHERE id=$1 AND edit_hold_id=$2`, entryID, edit.EditID)
			if err != nil {
				return err
			}
			if count, err := result.RowsAffected(); err != nil || count == 0 {
				return err
			}
			return wakeEditedQueueTx(ctx, tx, channel, userID, threadID, entryID)
		case action == "renew" && entry.activeEdit != edit.EditID:
			status = "expired"
		case entry.activeEdit != "" && entry.activeEdit != edit.EditID:
			status = "busy"
		default:
			status = "held"
			_, err = tx.ExecContext(ctx, `UPDATE space_agent_queue SET edit_hold_id=$2,edit_hold_until=clock_timestamp()+interval '120 seconds' WHERE id=$1`, entryID, edit.EditID)
			return err
		}
		return nil
	})
	return status, err
}

func wakeEditedQueueTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, userID, threadID, entryID string) error {
	var next bool
	err := tx.QueryRowContext(ctx, `SELECT id=$2 AND NOT EXISTS(SELECT FROM space_agent_leases WHERE thread_id=$1)
        FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, threadID, entryID).Scan(&next)
	if err != nil || !next {
		return err
	}
	return announceAgentQueueNextTx(ctx, tx, channel, userID, threadID)
}

// A closed laptop cannot release its edit. Eligibility uses the database
// clock directly, so the sweeper only has to wake an idle queue again.
func (db *Database) ReleaseExpiredQueueEdits(ctx context.Context) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		threads, err := queueThreadsTx(ctx, tx, `SELECT t.id FROM space_agent_threads t
            WHERE t.id IN (SELECT thread_id FROM space_agent_queue WHERE edit_hold_until<=now())
            ORDER BY t.id LIMIT 100 FOR UPDATE OF t SKIP LOCKED`)
		if err != nil {
			return err
		}
		for _, thread := range threads {
			released, err := queueThreadsTx(ctx, tx, `UPDATE space_agent_queue SET edit_hold_id=NULL,edit_hold_until=NULL
                WHERE thread_id=$1 AND edit_hold_until<=now() RETURNING id`, thread)
			if err != nil {
				return err
			}
			if len(released) == 0 {
				continue
			}
			space, channel, err := agentThreadPlaceTx(ctx, tx, thread)
			if err != nil {
				return err
			}
			var head string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, thread).Scan(&head); err != nil {
				return err
			}
			for _, entry := range released {
				if head == entry {
					if err := wakeEditedQueueTx(ctx, tx, &agentChannel{spaceID: space, conversationID: channel}, "", thread, head); err != nil {
						return err
					}
					break
				}
			}
		}
		return nil
	})
}
