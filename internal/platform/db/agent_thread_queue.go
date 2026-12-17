package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

type AgentQueueEntry struct {
	localSteerPrompt *string
	scope            string
	activeEdit       string
	workflowTimed    bool
	Revision         string          `json:"revision"`
	Pinned           bool            `json:"target_pinned,omitempty"`
	HostOnly         bool            `json:"host_only,omitempty"`
	ID               string          `json:"id"`
	ThreadID         string          `json:"thread_id"`
	SenderUserID     string          `json:"sender_user_id"`
	Position         int64           `json:"position"`
	Body             json.RawMessage `json:"body"`
	ClientNonce      string          `json:"client_nonce"`
	CreatedAt        time.Time       `json:"created_at"`
	EditedAt         *time.Time      `json:"edited_at"`
	Target           *string         `json:"target_device_id"`
	TargetUserID     *string         `json:"target_user_id,omitempty"`
	Refused          *string         `json:"refused"`
}

type AgentClaim struct {
	WorkflowTimeouts  bool
	ExpectedRevision  string
	EnvironmentSchema int
	DeviceID          string
	Body              json.RawMessage
	ConnectionID      string
}

type AgentPin struct {
	Message  AgentThreadMessage `json:"message"`
	PinnedBy string             `json:"pinned_by"`
	PinnedAt time.Time          `json:"pinned_at"`
}

const agentQueueColumns = `id,thread_id,sender_user_id,position,body,client_nonce,created_at,edited_at,target_device_id,target_user_id,target_refused,target_pinned,host_only,environment_scope,CASE WHEN edit_hold_until>clock_timestamp() THEN edit_hold_id::text ELSE '' END,workflow_timed`

func (db *Database) scanAgentQueueEntry(row interface{ Scan(...any) error }) (*AgentQueueEntry, error) {
	entry := &AgentQueueEntry{}
	var stored []byte
	if err := row.Scan(&entry.ID, &entry.ThreadID, &entry.SenderUserID, &entry.Position, &stored,
		&entry.ClientNonce, &entry.CreatedAt, &entry.EditedAt, &entry.Target, &entry.TargetUserID, &entry.Refused, &entry.Pinned, &entry.HostOnly, &entry.scope, &entry.activeEdit, &entry.workflowTimed); err != nil {
		return entry, err
	}
	var err error
	entry.Revision = entry.revision(stored)
	entry.Body, err = db.openAtRest("space_agent_queue", "body", entry.ID, stored)
	return entry, err
}

func (db *Database) agentQueueEntryByNonceTx(ctx context.Context, tx *sql.Tx, threadID, userID, nonce string) (*AgentQueueEntry, error) {
	entry, err := db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `SELECT `+agentQueueColumns+` FROM space_agent_queue
		WHERE thread_id=$1 AND sender_user_id=$2 AND client_nonce=$3`, threadID, userID, nonce))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return entry, err
}

func (db *Database) insertAgentQueueEntryTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID string, entry *AgentQueueEntry) error {
	entry.ID = "agent_queue_" + uuid.NewString()
	entry.ThreadID = threadID
	scope, err := agentSessionScopeTx(ctx, tx, channel, entry.SenderUserID, threadID)
	if err != nil {
		return err
	}
	stored, err := db.sealAtRest("space_agent_queue", "body", entry.ID, entry.Body)
	if err != nil {
		return err
	}
	entry.Revision = entry.revision(stored)
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_queue(id,thread_id,space_id,sender_user_id,body,client_nonce,target_device_id,target_user_id,target_pinned,host_only,environment_scope,workflow_timed,local_steer_prompt_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING position,created_at`, entry.ID, threadID, channel.spaceID, entry.SenderUserID,
		stored, entry.ClientNonce, entry.Target, entry.TargetUserID, entry.Pinned, entry.HostOnly, scope, entry.workflowTimed, entry.localSteerPrompt).Scan(&entry.Position, &entry.CreatedAt); err != nil {
		return err
	}
	if err := syncAgentThreadStorageTx(ctx, tx, channel.spaceID, threadID, entry.SenderUserID); err != nil {
		return err
	}
	return recordAgentThreadEventTx(ctx, tx, channel, entry.SenderUserID, "agent_thread.queue_changed", threadID, nil)
}

func (db *Database) AgentThreadQueue(ctx context.Context, userID, spaceID, conversationID, threadID string) ([]AgentQueueEntry, error) {
	entries := []AgentQueueEntry{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+agentQueueColumns+` FROM space_agent_queue WHERE thread_id=$1 ORDER BY position`, threadID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			entry, err := db.scanAgentQueueEntry(rows)
			if err != nil {
				return err
			}
			entries = append(entries, *entry)
		}
		return rows.Err()
	})
	return entries, err
}

func (db *Database) ownAgentQueueEntryTx(ctx context.Context, tx *sql.Tx, threadID, entryID, userID string) (*AgentQueueEntry, error) {
	entry, err := db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `SELECT `+agentQueueColumns+` FROM space_agent_queue
		WHERE id=$1 AND thread_id=$2 FOR UPDATE`, entryID, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if userID != "" && entry.SenderUserID != userID {
		return nil, ErrSpaceForbidden
	}
	return entry, nil
}

func (db *Database) EditAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID string, body json.RawMessage) (*AgentQueueEntry, error) {
	return db.EditAgentQueueEntryWithHold(ctx, userID, spaceID, conversationID, threadID, entryID, body, AgentQueueEdit{})
}

func (db *Database) EditAgentQueueEntryWithHold(ctx context.Context, userID, spaceID, conversationID, threadID, entryID string, body json.RawMessage, edit AgentQueueEdit) (*AgentQueueEntry, error) {
	if mentionThread(threadID) {
		return nil, ErrSpaceForbidden
	}
	var out *AgentQueueEntry
	body, err := cleanAgentBody(body, MaxAgentMessageBytes)
	if err != nil {
		return nil, err
	}
	if _, timed := workflowBodyTimeout(body); timed {
		return nil, ErrSpaceInvalid
	}
	stored, err := db.sealAtRest("space_agent_queue", "body", entryID, body)
	if err != nil {
		return nil, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if entry.workflowTimed {
			return ErrSpaceForbidden
		}
		if err := edit.check(entry); err != nil {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(body)-len(entry.Body))); err != nil {
			return err
		}
		if out, err = db.scanAgentQueueEntry(tx.QueryRowContext(ctx, `UPDATE space_agent_queue SET body=$2,edited_at=now(),edit_hold_id=NULL,edit_hold_until=NULL
			WHERE id=$1 RETURNING `+agentQueueColumns, entryID, stored)); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
			return err
		}
		// Also wake a head saved by an older client between expiry and cleanup.
		return wakeEditedQueueTx(ctx, tx, channel, userID, threadID, entryID)
	})
	return out, err
}

func (db *Database) WithdrawAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID string, conns AgentConnections) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if entry.activeEdit != "" {
			return ErrAgentThreadBusy
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_agent_queue WHERE id=$1`, entryID); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
			return err
		}
		lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
		if err != nil || lease != nil {
			return err
		}
		return announceAgentQueueNextTx(ctx, tx, channel, userID, threadID)
	})
}

func (db *Database) ClaimAgentQueueEntry(ctx context.Context, userID, spaceID, conversationID, threadID, entryID string, in AgentClaim, conns AgentConnections) (AgentSent, error) {
	var out AgentSent
	var claimed []byte
	if len(in.Body) > 0 {
		var err error
		if claimed, err = cleanAgentBody(in.Body, MaxAgentMessageBytes); err != nil {
			return out, err
		}
		if _, timed := workflowBodyTimeout(claimed); timed {
			return out, ErrSpaceInvalid
		}
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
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
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, threadID, entryID, userID)
		if err != nil {
			return err
		}
		if entry.activeEdit != "" {
			return ErrAgentThreadBusy
		}
		if in.ExpectedRevision != "" && in.ExpectedRevision != entry.Revision {
			return ErrAgentRequestStale
		}
		timeout, timed := workflowBodyTimeout(entry.Body)
		if timed != entry.workflowTimed || (timed && (!timeout.valid() || !validTimedClaim(entry, in, userID))) {
			return ErrAgentRequestStale
		}
		if timed {
			if err := privateTimedThreadTx(ctx, tx, channel, thread, userID); err != nil {
				return err
			}
		}
		// A pre-revision desktop may have read this prompt before the edit.
		// Never send an old cached body once the author changed the queue.
		if !entry.HostOnly && in.ExpectedRevision == "" && entry.EditedAt != nil && claimed != nil {
			if !sameQueueBody(entry.Body, claimed) {
				return ErrAgentRequestStale
			}
			claimed = nil
		}
		lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
		if err != nil {
			return err
		}
		if lease != nil {
			return ErrAgentThreadBusy
		}
		var head string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM space_agent_queue WHERE thread_id=$1 ORDER BY position LIMIT 1`, threadID).Scan(&head); err != nil {
			return err
		}
		if head != entryID {
			return ErrAgentNotNext
		}
		env, err := agentEnvironmentTx(ctx, tx, channel, userID, threadID)
		if err != nil {
			return err
		}
		if !env.CanRun {
			return ErrAgentRequestStale
		}
		if env.Revision != 0 || timed {
			if in.EnvironmentSchema != 1 || !entry.HostOnly || entry.Target == nil || in.DeviceID == "" || *entry.Target != in.DeviceID || entry.scope == "" {
				return ErrAgentRequestStale
			}
			if err = requireAgentHostTx(ctx, tx, in.ConnectionID, userID, in.DeviceID); err != nil {
				return err
			}
			if env.Revision != 0 {
				out.EnvironmentSchema = 1
			}
		}
		if entry.HostOnly {
			var eligible bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM device_presence WHERE connection_id=$1 AND user_id=$2 AND role='host')", in.ConnectionID, userID).Scan(&eligible); err != nil {
				return err
			}
			if !eligible || claimed != nil {
				return ErrAgentOtherDevice
			}
		}
		if entry.Target != nil {
			if err := claimTargetedTx(ctx, tx, userID, entry, in.ConnectionID); err != nil {
				return err
			}
		}
		if in.ConnectionID == "" || conns == nil || !conns.Live(userID, in.ConnectionID) {
			return ErrAgentNoConnection
		}
		body := []byte(entry.Body)
		if claimed != nil {
			body = claimed
		}
		if err := RequireStorageRoomTx(ctx, tx, entry.SenderUserID, spaceID, int64(len(body)-len(entry.Body))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_agent_queue WHERE id=$1`, entryID); err != nil {
			return err
		}
		message := &AgentThreadMessage{SenderUserID: entry.SenderUserID, Kind: "person", Body: body, ClientNonce: entry.ClientNonce}
		if err := db.insertAgentMessageTx(ctx, tx, channel, threadID, message); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
			return err
		}
		out.Message, out.Lease = message, true
		scope, err := agentSessionScopeTx(ctx, tx, channel, userID, threadID)
		if err != nil {
			return err
		}
		if entry.scope != "" && entry.scope != scope {
			return ErrAgentRequestStale
		}
		out.SessionScope = scope
		return grantAgentLeaseTx(ctx, tx, channel, threadID, userID, in.ConnectionID, message.ID, scope, env.Engine, entry.HostOnly)
	})
	if err != nil {
		return AgentSent{}, err
	}
	return out, nil
}

func (db *Database) MarkAgentThreadRead(ctx context.Context, userID, spaceID, conversationID, threadID string, seq int64) (int64, error) {
	readSeq := int64(0)
	if seq < 0 {
		return 0, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_thread_reads(thread_id,user_id,read_seq)
			SELECT $1,$2,LEAST($3,t.last_seq, active.seq - 1)
 FROM space_agent_threads t LEFT JOIN space_agent_leases l ON l.thread_id=t.id
 LEFT JOIN space_agent_messages active ON active.id=l.turn_id
 WHERE t.id=$1
			ON CONFLICT(thread_id,user_id) DO UPDATE SET read_seq=GREATEST(space_agent_thread_reads.read_seq,excluded.read_seq),updated_at=now()
			RETURNING read_seq`, threadID, userID, seq).Scan(&readSeq); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, "read.agent_thread", threadID, map[string]any{"read_seq": readSeq})
	})
	return readSeq, err
}

func (db *Database) SetAgentMessagePinned(ctx context.Context, userID, spaceID, conversationID, threadID, messageID string, pinned bool) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.pins && thread.makerID != userID {
			return ErrSpaceForbidden
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_messages WHERE id=$1 AND thread_id=$2 AND kind<>'move')`, messageID, threadID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrSpaceNotFound
		}
		eventType := "agent_thread.unpinned"
		if pinned {
			eventType = "agent_thread.pinned"
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_agent_pins WHERE thread_id=$1`, threadID).Scan(&count); err != nil {
				return err
			}
			if count >= maxAgentPinsPerThread {
				return ErrSpaceLimit
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_pins(message_id,thread_id,pinned_by) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`,
				messageID, threadID, userID); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `DELETE FROM space_agent_pins WHERE message_id=$1 AND thread_id=$2`, messageID, threadID); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, eventType, threadID, map[string]any{"message_id": messageID})
	})
}

func (db *Database) AgentThreadPins(ctx context.Context, userID, spaceID, conversationID, threadID string) ([]AgentPin, error) {
	pins := []AgentPin{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.id,m.seq,m.thread_id,m.sender_user_id,m.runner_user_id,m.kind,m.reply_to,m.body,
			m.client_nonce,m.created_at,m.edited_at,m.stopped_by,COALESCE(m.move_to,''),m.move_version,p.pinned_by,p.pinned_at
			FROM space_agent_pins p JOIN space_agent_messages m ON m.id=p.message_id
			WHERE p.thread_id=$1 ORDER BY p.pinned_at DESC, m.seq DESC`, threadID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pin AgentPin
			var pinnedBy string
			var pinnedAt time.Time
			message, err := db.scanAgentMessage(pinScanner{rows, &pinnedBy, &pinnedAt})
			if err != nil {
				return err
			}
			pin.Message, pin.PinnedBy, pin.PinnedAt = *message, pinnedBy, pinnedAt
			pins = append(pins, pin)
		}
		return rows.Err()
	})
	return pins, err
}

type pinScanner struct {
	rows     *sql.Rows
	pinnedBy *string
	pinnedAt *time.Time
}

func (s pinScanner) Scan(dest ...any) error {
	return s.rows.Scan(append(dest, s.pinnedBy, s.pinnedAt)...)
}
