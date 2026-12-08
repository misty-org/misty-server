package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

type AgentThreadMessage struct {
	ID            string     `json:"id"`
	Seq           int64      `json:"seq"`
	ThreadID      string     `json:"thread_id"`
	SenderUserID  string     `json:"sender_user_id"`
	RunnerUserID  *string    `json:"runner_user_id"`
	Kind          string     `json:"kind"`
	ReplyTo       *string    `json:"reply_to"`
	Epoch         *int64     `json:"epoch"`
	Sealed        []byte     `json:"sealed"`
	ClientNonce   string     `json:"client_nonce,omitempty"`
	TurnNonce     string     `json:"turn_nonce,omitempty"`
	ToTurnNonce   string     `json:"to_turn_nonce,omitempty"`
	FolderVersion *int64     `json:"folder_version,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	EditedAt      *time.Time `json:"edited_at"`
	StoppedBy     *string    `json:"stopped_by"`
}

type AgentSend struct {
	Epoch        int64
	Sealed       []byte
	ClientNonce  string
	ConnectionID string
}

type AgentSent struct {
	Message *AgentThreadMessage `json:"message,omitempty"`
	Lease   bool                `json:"lease"`
	Queued  *AgentQueueEntry    `json:"queued,omitempty"`
}

type AgentTurn struct {
	Epoch        int64
	Sealed       []byte
	TurnNonce    string
	ConnectionID string
	ReplyTo      string
	Done         bool
}

type AgentSession struct {
	Epoch   *int64 `json:"epoch"`
	Sealed  []byte `json:"sealed"`
	Version int64  `json:"version"`
}

type AgentSessionWrite struct {
	Epoch        int64
	Sealed       []byte
	Version      int64
	Expected     int64
	ConnectionID string
}

const agentMessageColumns = `id,seq,thread_id,sender_user_id,runner_user_id,kind,reply_to,epoch,sealed,client_nonce,created_at,edited_at,stopped_by,COALESCE(move_to,''),move_version`

func scanAgentMessage(row interface{ Scan(...any) error }) (*AgentThreadMessage, error) {
	message := &AgentThreadMessage{}
	err := row.Scan(&message.ID, &message.Seq, &message.ThreadID, &message.SenderUserID, &message.RunnerUserID, &message.Kind,
		&message.ReplyTo, &message.Epoch, &message.Sealed, &message.ClientNonce, &message.CreatedAt, &message.EditedAt, &message.StoppedBy,
		&message.ToTurnNonce, &message.FolderVersion)
	if message.Kind == "agent" {
		message.TurnNonce, message.ClientNonce = message.ClientNonce, ""
	}
	return message, err
}

func agentMessageByNonceTx(ctx context.Context, tx *sql.Tx, threadID, userID, nonce string) (*AgentThreadMessage, error) {
	message, err := scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages
		WHERE thread_id=$1 AND sender_user_id=$2 AND client_nonce=$3`, threadID, userID, nonce))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return message, err
}

func insertAgentMessageTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID string, message *AgentThreadMessage) error {
	message.ID = "agent_message_" + uuid.NewString()
	message.ThreadID = threadID
	nonce := message.ClientNonce
	if message.Kind == "agent" {
		nonce = message.TurnNonce
	}
	var moveTo *string
	if message.Kind == "move" {
		moveTo = &message.ToTurnNonce
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_messages(id,thread_id,space_id,sender_user_id,runner_user_id,kind,reply_to,epoch,sealed,client_nonce,stopped_by,move_to,move_version)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING seq,created_at`,
		message.ID, threadID, channel.spaceID, message.SenderUserID, message.RunnerUserID, message.Kind, message.ReplyTo,
		message.Epoch, message.Sealed, nonce, message.StoppedBy, moveTo, message.FolderVersion).Scan(&message.Seq, &message.CreatedAt); err != nil {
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
			message, err := scanAgentMessage(rows)
			if err != nil {
				return err
			}
			messages = append(messages, *message)
		}
		return rows.Err()
	})
	return messages, err
}

func (db *Database) SendAgentThreadMessage(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentSend, conns AgentConnections) (AgentSent, error) {
	var out AgentSent
	epoch, err := ChannelSealedEpoch(in.Epoch, in.Sealed, MaxAgentMessageBytes)
	if err != nil {
		return out, err
	}
	nonce, err := cleanAgentNonce(in.ClientNonce)
	if err != nil {
		return out, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return ErrSpaceForbidden
		}
		if thread.importing {
			return ErrAgentImporting
		}
		if err := requireWritableEpochTx(ctx, tx, channel.projectID, epoch); err != nil {
			return err
		}
		if out.Message, err = agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out.Message != nil {
			if out.Message != nil {
				lease, err := agentLeaseTx(ctx, tx, threadID)
				out.Lease = lease != nil && lease.messageID == out.Message.ID && lease.connectionID == in.ConnectionID
				return err
			}
			return err
		}
		if out.Queued, err = agentQueueEntryByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out.Queued != nil {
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
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(in.Sealed))); err != nil {
			return err
		}
		if lease == nil && waiting == 0 && in.ConnectionID != "" && conns != nil && conns.Live(userID, in.ConnectionID) {
			message := &AgentThreadMessage{SenderUserID: userID, Kind: "person", Epoch: &in.Epoch, Sealed: in.Sealed, ClientNonce: nonce}
			if err := insertAgentMessageTx(ctx, tx, channel, threadID, message); err != nil {
				return err
			}
			out.Message, out.Lease = message, true
			return grantAgentLeaseTx(ctx, tx, channel, threadID, userID, in.ConnectionID, message.ID)
		}
		entry := &AgentQueueEntry{SenderUserID: userID, Epoch: in.Epoch, Sealed: in.Sealed, ClientNonce: nonce}
		if err := insertAgentQueueEntryTx(ctx, tx, channel, threadID, entry); err != nil {
			return err
		}
		out.Queued = entry
		if lease == nil {
			return announceAgentQueueNextTx(ctx, tx, channel, userID, threadID)
		}
		return nil
	})
	return out, err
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
	epoch, err := ChannelSealedEpoch(in.Epoch, in.Sealed, MaxAgentTurnBytes)
	if err != nil {
		return nil, false, err
	}
	nonce, err := cleanAgentNonce(in.TurnNonce)
	if err != nil {
		return nil, false, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return ErrSpaceForbidden
		}
		if err := requireWritableEpochTx(ctx, tx, channel.projectID, epoch); err != nil {
			return err
		}
		if out, err = agentMessageByNonceTx(ctx, tx, threadID, userID, nonce); err != nil || out != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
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
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(in.Sealed))); err != nil {
			return err
		}
		out = &AgentThreadMessage{SenderUserID: userID, RunnerUserID: &userID, Kind: "agent", ReplyTo: &lease.messageID,
			Epoch: &in.Epoch, Sealed: in.Sealed, TurnNonce: nonce}
		if in.Done && lease.stoppedBy.Valid {
			out.StoppedBy = &lease.stoppedBy.String
		}
		if err := insertAgentMessageTx(ctx, tx, channel, threadID, out); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_agent_leases SET turn_id=$2 WHERE thread_id=$1`, threadID, out.ID); err != nil {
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
	epoch, err := ChannelSealedEpoch(in.Epoch, in.Sealed, MaxAgentTurnBytes)
	if err != nil {
		return nil, false, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return ErrSpaceForbidden
		}
		if err := requireWritableEpochTx(ctx, tx, channel.projectID, epoch); err != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID)
		if err != nil {
			return err
		}
		if lease.importing || lease.moving || !lease.turnID.Valid || lease.turnID.String != turnID {
			return ErrAgentNotRunner
		}
		var previous int64
		if err := tx.QueryRowContext(ctx, `SELECT octet_length(sealed) FROM space_agent_messages WHERE id=$1`, turnID).Scan(&previous); err != nil {
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(in.Sealed))-previous); err != nil {
			return err
		}
		var stoppedBy *string
		if in.Done && lease.stoppedBy.Valid {
			stoppedBy = &lease.stoppedBy.String
		}
		if out, err = scanAgentMessage(tx.QueryRowContext(ctx, `UPDATE space_agent_messages SET epoch=$2,sealed=$3,edited_at=now(),
			stopped_by=COALESCE($4,stopped_by) WHERE id=$1 RETURNING `+agentMessageColumns, turnID, in.Epoch, in.Sealed, stoppedBy)); err != nil {
			return err
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.message_updated", threadID,
			map[string]any{"id": out.ID, "seq": out.Seq}); err != nil {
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
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT session_epoch,session_sealed,session_version FROM space_agent_threads WHERE id=$1`, threadID).
			Scan(&out.Epoch, &out.Sealed, &out.Version)
	})
	return out, err
}

func (db *Database) PutAgentThreadSession(ctx context.Context, userID, spaceID, conversationID, threadID string, in AgentSessionWrite) (int64, error) {
	next := int64(0)
	sealedEpoch, err := ChannelSealedEpoch(in.Epoch, in.Sealed, MaxAgentSessionBytes)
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
		if err := requireWritableEpochTx(ctx, tx, channel.projectID, sealedEpoch); err != nil {
			return err
		}
		if _, err := heldAgentLeaseTx(ctx, tx, threadID, userID, in.ConnectionID); err != nil {
			return err
		}
		var current, previous int64
		var previousBy sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT session_version,COALESCE(octet_length(session_sealed),0),session_by FROM space_agent_threads WHERE id=$1`,
			threadID).Scan(&current, &previous, &previousBy); err != nil {
			return err
		}
		if in.Expected != current {
			return AgentSessionStaleError{Version: current}
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(in.Sealed))-previous); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_agent_threads SET session_epoch=$2,session_sealed=$3,session_by=$4,
			session_version=$5,updated_at=now() WHERE id=$1 RETURNING session_version`, threadID, in.Epoch, in.Sealed, userID, in.Version).Scan(&next); err != nil {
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
