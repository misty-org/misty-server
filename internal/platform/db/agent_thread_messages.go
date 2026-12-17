package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

type AgentThreadMessage struct {
	AnswerStatuses []AgentDecision `json:"answer_statuses,omitempty"`
	ID             string          `json:"id"`
	Seq            int64           `json:"seq"`
	ThreadID       string          `json:"thread_id"`
	SenderUserID   string          `json:"sender_user_id"`
	RunnerUserID   *string         `json:"runner_user_id"`
	Kind           string          `json:"kind"`
	ReplyTo        *string         `json:"reply_to"`
	Body           json.RawMessage `json:"body"`
	ClientNonce    string          `json:"client_nonce,omitempty"`
	TurnNonce      string          `json:"turn_nonce,omitempty"`
	ToTurnNonce    string          `json:"to_turn_nonce,omitempty"`
	FolderVersion  *int64          `json:"folder_version,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	EditedAt       *time.Time      `json:"edited_at"`
	StoppedBy      *string         `json:"stopped_by"`
}

type AgentSend struct {
	mention             bool
	workflowTimeout     WorkflowTimeoutMS
	Voice               *VoiceAddress
	EnvironmentRevision int64
	HostOnly            bool
	Body                json.RawMessage
	ClientNonce         string
	ConnectionID        string
	Target              string
	SenderDevice        string
}

type AgentSent struct {
	EnvironmentSchema int                 `json:"environment_schema,omitempty"`
	SessionScope      string              `json:"session_scope,omitempty"`
	Message           *AgentThreadMessage `json:"message,omitempty"`
	Lease             bool                `json:"lease"`
	Queued            *AgentQueueEntry    `json:"queued,omitempty"`
}

type AgentTurn struct {
	WaitingNotice                 PushMessage
	FinishedNotice, StoppedNotice PushMessage
	Body                          json.RawMessage
	TurnNonce                     string
	ConnectionID                  string
	ReplyTo                       string
	Done                          bool
	Outcome                       string
	LimitedUntil                  *time.Time
}

type AgentSession struct {
	Body    json.RawMessage `json:"body"`
	Version int64           `json:"version"`
}

type AgentSessionWrite struct {
	Body         json.RawMessage
	Version      int64
	Expected     int64
	ConnectionID string
}

const agentMessageColumns = `id,seq,thread_id,sender_user_id,runner_user_id,kind,reply_to,body,client_nonce,created_at,edited_at,stopped_by,COALESCE(move_to,''),move_version`

func (db *Database) scanAgentMessage(row interface{ Scan(...any) error }) (*AgentThreadMessage, error) {
	message := &AgentThreadMessage{}
	var stored []byte
	err := row.Scan(&message.ID, &message.Seq, &message.ThreadID, &message.SenderUserID, &message.RunnerUserID, &message.Kind,
		&message.ReplyTo, &stored, &message.ClientNonce, &message.CreatedAt, &message.EditedAt, &message.StoppedBy,
		&message.ToTurnNonce, &message.FolderVersion)
	if err != nil {
		return message, err
	}
	if message.Kind == "agent" {
		message.TurnNonce, message.ClientNonce = message.ClientNonce, ""
	}
	message.Body, err = db.openAtRest("space_agent_messages", "body", message.ID, stored)
	return message, err
}

func (db *Database) agentMessageByNonceTx(ctx context.Context, tx *sql.Tx, threadID, userID, nonce string) (*AgentThreadMessage, error) {
	message, err := db.scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages
		WHERE thread_id=$1 AND sender_user_id=$2 AND client_nonce=$3`, threadID, userID, nonce))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return message, err
}

func (db *Database) insertAgentMessageTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID string, message *AgentThreadMessage) error {
	message.ID = "agent_message_" + uuid.NewString()
	message.ThreadID = threadID
	nonce := message.ClientNonce
	if message.Kind == "agent" {
		nonce = message.TurnNonce
	}
	var moveTo *string
	var stored []byte
	if message.Kind == "move" {
		moveTo = &message.ToTurnNonce
	} else {
		var err error
		if stored, err = db.sealAtRest("space_agent_messages", "body", message.ID, message.Body); err != nil {
			return err
		}
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_messages(id,thread_id,space_id,sender_user_id,runner_user_id,kind,reply_to,body,client_nonce,stopped_by,move_to,move_version)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING seq,created_at`,
		message.ID, threadID, channel.spaceID, message.SenderUserID, message.RunnerUserID, message.Kind, message.ReplyTo,
		stored, nonce, message.StoppedBy, moveTo, message.FolderVersion).Scan(&message.Seq, &message.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET last_seq=GREATEST(last_seq,$2),updated_at=now() WHERE id=$1`, threadID, message.Seq); err != nil {
		return err
	}
	if err := syncAgentThreadStorageTx(ctx, tx, channel.spaceID, threadID, message.SenderUserID); err != nil {
		return err
	}
	return recordAgentThreadEventTx(ctx, tx, channel, message.SenderUserID, "agent_thread.message", threadID,
		map[string]any{"id": message.ID, "seq": message.Seq})
}

func (db *Database) AgentThreadMessages(ctx context.Context, userID, spaceID, conversationID, threadID string, before int64, limit int) ([]AgentThreadMessage, error) {
	if limit <= 0 {
		limit = DefaultAgentMessagePage
	}
	if limit > MaxAgentMessagePage {
		limit = MaxAgentMessagePage
	}
	if before <= 0 {
		before = 1<<63 - 1
	}
	messages := []AgentThreadMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages
			WHERE thread_id=$1 AND seq<$2 ORDER BY seq DESC LIMIT $3`, threadID, before, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			message, err := db.scanAgentMessage(rows)
			if err != nil {
				return err
			}
			messages = append(messages, *message)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return db.loadAgentAnswerStatusesTx(ctx, tx, userID, threadID, messages)
	})
	return messages, err
}

func (db *Database) SendAgentThreadMessage(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentSend, conns AgentConnections) (AgentSent, error) {
	var out AgentSent
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return db.sendAgentThreadMessageTx(ctx, tx, userID, spaceID, conversationID, threadID, in, conns, &out)
	})
	if err != nil {
		return AgentSent{}, err
	}
	return out, nil
}

func (db *Database) sendAgentThreadMessageTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, threadID string, in AgentSend, conns AgentConnections, out *AgentSent) error {
	if mentionThread(threadID) != in.mention {
		return ErrSpaceForbidden
	}
	body, err := cleanAgentBody(in.Body, MaxAgentMessageBytes)
	if err != nil {
		return err
	}
	nonce, err := cleanAgentNonce(in.ClientNonce)
	if err != nil {
		return err
	}
	timeout, timed := workflowBodyTimeout(body)
	if timed != (in.workflowTimeout != 0) || (timed && (!in.HostOnly || timeout != in.workflowTimeout || !timeout.valid())) {
		return ErrSpaceInvalid
	}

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
	if timed {
		if err := privateTimedThreadTx(ctx, tx, channel, thread, userID); err != nil {
			return err
		}
	}
	// An explicit host target is distinct from the Desktop connection on
	// the same machine. Require remote-control consent for both.
	senderDevice := in.SenderDevice
	if in.HostOnly {
		senderDevice = ""
	}
	target, targetUser, err := agentQueueTargetTx(ctx, tx, userID, senderDevice, in.Target, false)
	if err != nil {
		return err
	}
	if in.HostOnly && target == nil {
		return ErrDeviceNotFound
	}
	if out.Message, err = db.agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out.Message != nil {
		if out.Message != nil {
			lease, err := agentLeaseTx(ctx, tx, threadID)
			out.Lease = lease != nil && lease.messageID == out.Message.ID && lease.connectionID == in.ConnectionID
			return err
		}
		return err
	}
	if out.Queued, err = db.agentQueueEntryByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out.Queued != nil {
		return err
	}
	lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
	if err != nil {
		return err
	}
	var waiting int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_agent_queue WHERE thread_id=$1`, threadID).Scan(&waiting); err != nil {
		return err
	}
	if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(body)+atRestOverhead)); err != nil {
		return err
	}
	env, err := agentEnvironmentTx(ctx, tx, channel, userID, threadID)
	if err != nil {
		return err
	}
	if !env.CanRun || env.Revision != in.EnvironmentRevision || (env.Revision != 0 && (!in.HostOnly || target == nil)) {
		return ErrAgentRequestStale
	}
	if in.Voice != nil {
		if err := in.Voice.authorizeTx(ctx, tx, userID, env); err != nil {
			return err
		}
	}
	if target == nil && lease == nil && waiting == 0 && in.ConnectionID != "" && conns != nil && conns.Live(userID, in.ConnectionID) {
		message := &AgentThreadMessage{SenderUserID: userID, Kind: "person", Body: body, ClientNonce: nonce}
		if err := db.insertAgentMessageTx(ctx, tx, channel, threadID, message); err != nil {
			return err
		}
		out.Message, out.Lease = message, true
		scope, err := agentSessionScopeTx(ctx, tx, channel, userID, threadID)
		if err != nil {
			return err
		}
		out.SessionScope = scope
		return grantAgentLeaseTx(ctx, tx, channel, threadID, userID, in.ConnectionID, message.ID, scope, env.Engine, in.HostOnly)
	}
	entry := &AgentQueueEntry{SenderUserID: userID, Body: body, ClientNonce: nonce, Target: target, TargetUserID: targetUser, Pinned: in.Target != "", HostOnly: in.HostOnly, workflowTimed: timed}
	// A target on the sending desktop normalizes to nil. Preserve proof that
	// the same local connection owned the active reply when the pin was set.
	if entry.Pinned && target == nil && !in.HostOnly && ValidDeviceID(senderDevice) &&
		lease != nil && !lease.host && lease.userID == userID && lease.device.String == senderDevice &&
		in.ConnectionID != "" && in.ConnectionID == lease.connectionID && lease.messageID != "" {
		entry.localSteerPrompt = &lease.messageID
	}
	if err := db.insertAgentQueueEntryTx(ctx, tx, channel, threadID, entry); err != nil {
		return err
	}
	out.Queued = entry
	if lease == nil {
		return announceAgentQueueNextTx(ctx, tx, channel, userID, threadID)
	}
	return nil
}

func heldAgentLeaseTx(ctx context.Context, tx *sql.Tx, threadID, userID, connectionID string) (*agentLease, error) {
	lease, err := agentLeaseTx(ctx, tx, threadID)
	if err != nil {
		return nil, err
	}
	if lease == nil || connectionID == "" || lease.userID != userID || lease.connectionID != connectionID {
		return nil, ErrAgentNotRunner
	}
	return lease, nil
}

func (db *Database) PostAgentTurn(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentTurn) (*AgentThreadMessage, bool, error) {
	var out *AgentThreadMessage
	released := false
	body, err := cleanAgentBody(in.Body, MaxAgentTurnBytes)
	if err != nil {
		return nil, false, err
	}
	nonce, err := cleanAgentNonce(in.TurnNonce)
	if err != nil {
		return nil, false, err
	}
	if err := cleanAgentTurnOutcome(in); err != nil {
		return nil, false, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		if out, err = db.agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if err = validateAgentCheckpointTx(ctx, tx, channel, threadID, lease, in.Done); err != nil {
			return err
		}
		if lease.importing || lease.moving {
			return ErrAgentNotRunner
		}
		if in.ReplyTo != "" && in.ReplyTo != lease.messageID {
			return ErrSpaceInvalid
		}
		if lease.turnID.Valid {
			return ErrAgentTurnStored
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(body)+atRestOverhead)); err != nil {
			return err
		}
		out = &AgentThreadMessage{SenderUserID: userID, RunnerUserID: &userID, Kind: "agent", ReplyTo: &lease.messageID,
			Body: body, TurnNonce: nonce}
		if in.Done && lease.stoppedBy.Valid {
			out.StoppedBy = &lease.stoppedBy.String
		}
		if err := db.insertAgentMessageTx(ctx, tx, channel, threadID, out); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_agent_leases SET turn_id=$2 WHERE thread_id=$1`, threadID, out.ID); err != nil {
			return err
		}
		if err := storeAgentTurnOutcomeTx(ctx, tx, channel, userID, threadID, out.ID, lease, in); err != nil {
			return err
		}
		if in.Done {
			released, err = releaseAgentLeaseTx(ctx, tx, channel, userID, threadID, in.ConnectionID)
		}
		return err
	})
	return out, released, err
}

func (db *Database) UpdateAgentTurn(ctx context.Context, userID, spaceID, conversationID, threadID, turnID string, in AgentTurn) (*AgentThreadMessage, bool, error) {
	var out *AgentThreadMessage
	released := false
	body, err := cleanAgentBody(in.Body, MaxAgentTurnBytes)
	if err != nil {
		return nil, false, err
	}
	stored, err := db.sealAtRest("space_agent_messages", "body", turnID, body)
	if err != nil {
		return nil, false, err
	}
	if err := cleanAgentTurnOutcome(in); err != nil {
		return nil, false, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return channel.sendRefused()
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if err = validateAgentCheckpointTx(ctx, tx, channel, threadID, lease, in.Done); err != nil {
			return err
		}
		if lease.importing || lease.moving || !lease.turnID.Valid || lease.turnID.String != turnID {
			return ErrAgentNotRunner
		}
		var previous int64
		if err := tx.QueryRowContext(ctx, `SELECT octet_length(body) FROM space_agent_messages WHERE id=$1`, turnID).Scan(&previous); err != nil {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(stored))-previous); err != nil {
			return err
		}
		var stoppedBy *string
		if in.Done && lease.stoppedBy.Valid {
			stoppedBy = &lease.stoppedBy.String
		}
		if out, err = db.scanAgentMessage(tx.QueryRowContext(ctx, `UPDATE space_agent_messages SET body=$2,edited_at=now(),
			stopped_by=COALESCE($3,stopped_by) WHERE id=$1 RETURNING `+agentMessageColumns, turnID, stored, stoppedBy)); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.message_updated", threadID,
			map[string]any{"id": out.ID, "seq": out.Seq}); err != nil {
			return err
		}
		if err := storeAgentTurnOutcomeTx(ctx, tx, channel, userID, threadID, out.ID, lease, in); err != nil {
			return err
		}
		if in.Done {
			released, err = releaseAgentLeaseTx(ctx, tx, channel, userID, threadID, in.ConnectionID)
		}
		return err
	})
	return out, released, err
}

func (db *Database) AgentThreadSession(ctx context.Context, userID, spaceID, conversationID, threadID string) (AgentSession, error) {
	var out AgentSession
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false)
		if err != nil {
			return err
		}
		var stored []byte
		var scope string
		if ch.canSend {
			scope, err = agentSessionScopeTx(ctx, tx, ch, userID, threadID)
			if err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN session_by=$2 AND session_scope=$3 AND session_scope<>'' THEN session_state END,session_version FROM space_agent_threads WHERE id=$1`, threadID, userID, scope).
			Scan(&stored, &out.Version); err != nil {
			return err
		}
		out.Body, err = db.openAtRest("space_agent_threads", "session_state", threadID, stored)
		return err
	})
	return out, err
}

func (db *Database) PutAgentThreadSession(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentSessionWrite) (int64, error) {
	next := int64(0)
	body, err := cleanAgentBody(in.Body, MaxAgentSessionBytes)
	if err != nil {
		return 0, err
	}
	stored, err := db.sealAtRest("space_agent_threads", "session_state", threadID, body)
	if err != nil {
		return 0, err
	}
	if in.Expected < 0 || in.Version != in.Expected+1 {
		return 0, ErrSpaceInvalid
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if channel.outsider {
			return ErrAgentProjectMember
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if lease.messageID != "" {
			if err = validateAgentRunTx(ctx, tx, channel, threadID, lease); err != nil {
				return err
			}
		}
		var current, previous int64
		var previousBy sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT session_version,COALESCE(octet_length(session_state),0),session_by FROM space_agent_threads WHERE id=$1`,
			threadID).Scan(&current, &previous, &previousBy); err != nil {
			return err
		}
		if in.Expected != current {
			return AgentSessionStaleError{Version: current}
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(stored))-previous); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_agent_threads SET session_state=$2,session_by=$3,
			session_version=$4,session_scope=(SELECT session_scope FROM space_agent_leases WHERE thread_id=$1),updated_at=now() WHERE id=$1 RETURNING session_version`, threadID, stored, userID, in.Version).Scan(&next); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if previousBy.Valid && previousBy.String != userID {
			return syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, previousBy.String)
		}
		return nil
	})
	return next, err
}
