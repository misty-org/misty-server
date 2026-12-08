package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	MaxAgentImportItems = 200
	MaxAgentImportBytes = 16 << 20
	agentImportSkew     = 5 * time.Minute
)

var agentImportEarliest = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

type AgentImportItem struct {
	Kind      string
	Nonce     string
	Epoch     int64
	Sealed    []byte
	CreatedAt time.Time
}

type AgentImported struct {
	ID          string    `json:"id"`
	Seq         int64     `json:"seq"`
	Kind        string    `json:"kind"`
	ReplyTo     *string   `json:"reply_to"`
	ClientNonce string    `json:"client_nonce,omitempty"`
	TurnNonce   string    `json:"turn_nonce,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type AgentImport struct {
	Messages []AgentImported `json:"messages"`
	LastSeq  int64           `json:"last_seq"`
	Lease    bool            `json:"lease"`
}

func cleanAgentImportItems(items []AgentImportItem, now time.Time) ([]AgentImportItem, []uint64, error) {
	if len(items) == 0 || len(items) > MaxAgentImportItems {
		return nil, nil, ErrSpaceInvalid
	}
	clean := make([]AgentImportItem, 0, len(items))
	seen := map[string]bool{}
	epochSeen := map[uint64]bool{}
	epochs := []uint64{}
	total := 0
	for _, item := range items {
		limit := MaxAgentMessageBytes
		switch item.Kind {
		case "person":
		case "agent":
			limit = MaxAgentTurnBytes
		default:
			return nil, nil, ErrSpaceInvalid
		}
		epoch, err := ChannelSealedEpoch(item.Epoch, item.Sealed, limit)
		if err != nil {
			return nil, nil, err
		}
		nonce, err := cleanAgentNonce(item.Nonce)
		if err != nil {
			return nil, nil, err
		}
		if seen[nonce] {
			return nil, nil, ErrSpaceInvalid
		}
		seen[nonce] = true
		total += len(item.Sealed)
		if total > MaxAgentImportBytes {
			return nil, nil, ErrSpaceInvalid
		}
		created := item.CreatedAt.UTC()
		if created.Before(agentImportEarliest) || created.After(now.Add(agentImportSkew)) {
			return nil, nil, ErrSpaceInvalid
		}
		if created.After(now) {
			created = now
		}
		if !epochSeen[epoch] {
			epochSeen[epoch] = true
			epochs = append(epochs, epoch)
		}
		clean = append(clean, AgentImportItem{Kind: item.Kind, Nonce: nonce, Epoch: item.Epoch, Sealed: item.Sealed, CreatedAt: created})
	}
	return clean, epochs, nil
}

func agentImportAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, threadID string) (*agentChannel, *agentThreadRow, error) {
	channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
	if err != nil {
		return nil, nil, err
	}
	if thread.makerID != userID || !channel.canSend {
		return nil, nil, ErrSpaceForbidden
	}
	return channel, thread, nil
}

func requireAgentImportingTx(thread *agentThreadRow) error {
	if !thread.importing || thread.open {
		return ErrAgentNotImporting
	}
	return nil
}

func takeAgentImportLeaseTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, threadID, userID, connectionID string, conns AgentConnections) error {
	if connectionID == "" || conns == nil || !conns.Live(userID, connectionID) {
		return ErrAgentNoConnection
	}
	lease, err := liveAgentLeaseTx(ctx, tx, channel, threadID, conns)
	if err != nil {
		return err
	}
	if lease != nil {
		if lease.importing && lease.userID == userID && lease.connectionID == connectionID {
			return nil
		}
		return ErrAgentThreadBusy
	}
	var folder bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_thread_manifests WHERE thread_id=$1)`, threadID).Scan(&folder); err != nil {
		return err
	}
	if folder {
		return ErrAgentFolderExists
	}
	return grantAgentImportLeaseTx(ctx, tx, channel, threadID, userID, connectionID)
}

func importedAgentMessage(message *AgentThreadMessage) AgentImported {
	return AgentImported{ID: message.ID, Seq: message.Seq, Kind: message.Kind, ReplyTo: message.ReplyTo,
		ClientNonce: message.ClientNonce, TurnNonce: message.TurnNonce, CreatedAt: message.CreatedAt}
}

func (db *Database) ImportAgentThreadMessages(ctx context.Context, userID, spaceID, conversationID, threadID string, items []AgentImportItem, connectionID string, conns AgentConnections) (AgentImport, error) {
	out := AgentImport{Messages: []AgentImported{}}
	items, epochs, err := cleanAgentImportItems(items, time.Now().UTC())
	if err != nil {
		return out, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentImportAccessTx(ctx, tx, userID, spaceID, conversationID, threadID)
		if err != nil {
			return err
		}
		if err := requireAgentImportingTx(thread); err != nil {
			return err
		}
		for _, epoch := range epochs {
			if err := requireWritableEpochTx(ctx, tx, channel.projectID, epoch); err != nil {
				return err
			}
		}
		var lastPerson *string
		var latest string
		err = tx.QueryRowContext(ctx, `SELECT id FROM space_agent_messages WHERE thread_id=$1 AND kind='person' ORDER BY seq DESC LIMIT 1`,
			threadID).Scan(&latest)
		switch {
		case err == nil:
			lastPerson = &latest
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		stored := make([]*AgentThreadMessage, len(items))
		var fresh int64
		for i, item := range items {
			message, err := agentMessageByNonceTx(ctx, tx, threadID, userID, item.Nonce)
			if err != nil {
				return err
			}
			if message != nil && message.Kind != item.Kind {
				return ErrSpaceInvalid
			}
			stored[i] = message
			if message == nil {
				fresh += int64(len(item.Sealed))
			}
		}
		if fresh > 0 {
			if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, fresh); err != nil {
				return err
			}
		}
		for i, item := range items {
			message := stored[i]
			if message == nil {
				message = &AgentThreadMessage{ID: "agent_message_" + uuid.NewString(), ThreadID: threadID, SenderUserID: userID,
					Kind: item.Kind, Epoch: &item.Epoch, Sealed: item.Sealed, CreatedAt: item.CreatedAt}
				if item.Kind == "agent" {
					message.RunnerUserID, message.ReplyTo, message.TurnNonce = &userID, lastPerson, item.Nonce
				} else {
					message.ClientNonce = item.Nonce
				}
				if err := tx.QueryRowContext(ctx, `INSERT INTO space_agent_messages(id,thread_id,space_id,sender_user_id,runner_user_id,kind,reply_to,epoch,sealed,client_nonce,created_at)
					VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING seq,created_at`,
					message.ID, threadID, channel.spaceID, userID, message.RunnerUserID, message.Kind, message.ReplyTo,
					message.Epoch, message.Sealed, item.Nonce, message.CreatedAt).Scan(&message.Seq, &message.CreatedAt); err != nil {
					return err
				}
			}
			if message.Kind == "person" {
				id := message.ID
				lastPerson = &id
			}
			out.Messages = append(out.Messages, importedAgentMessage(message))
		}
		if fresh > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET last_seq=GREATEST(last_seq,
				(SELECT COALESCE(max(seq),0) FROM space_agent_messages WHERE thread_id=$1)),updated_at=now() WHERE id=$1`, threadID); err != nil {
				return err
			}
			if err := syncAgentThreadStorageTx(ctx, tx, channel.spaceID, threadID, userID); err != nil {
				return err
			}
			if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.updated", threadID,
				map[string]any{"removed_user_ids": []string{}}); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT last_seq FROM space_agent_threads WHERE id=$1`, threadID).Scan(&out.LastSeq); err != nil {
			return err
		}
		if connectionID == "" {
			return nil
		}
		if err := takeAgentImportLeaseTx(ctx, tx, channel, threadID, userID, connectionID, conns); err != nil {
			return err
		}
		out.Lease = true
		return nil
	})
	return out, err
}

func (db *Database) TakeAgentImportLease(ctx context.Context, userID, spaceID, conversationID, threadID, connectionID string, conns AgentConnections) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentImportAccessTx(ctx, tx, userID, spaceID, conversationID, threadID)
		if err != nil {
			return err
		}
		if err := requireAgentImportingTx(thread); err != nil {
			return err
		}
		return takeAgentImportLeaseTx(ctx, tx, channel, threadID, userID, connectionID, conns)
	})
}

func (db *Database) FinishAgentThreadImport(ctx context.Context, userID, spaceID, conversationID, threadID string) (AgentThread, string, error) {
	var out AgentThread
	released := ""
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentImportAccessTx(ctx, tx, userID, spaceID, conversationID, threadID)
		if err != nil {
			return err
		}
		if !thread.imported {
			return ErrAgentNotImporting
		}
		if thread.importing {
			err := tx.QueryRowContext(ctx, `DELETE FROM space_agent_leases WHERE thread_id=$1 AND import RETURNING connection_id`, threadID).Scan(&released)
			switch {
			case err == nil:
				if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.lease", threadID, map[string]any{"user_id": nil}); err != nil {
					return err
				}
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET import_done_at=now(),updated_at=now() WHERE id=$1`, threadID); err != nil {
				return err
			}
			if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.updated", threadID,
				map[string]any{"removed_user_ids": []string{}}); err != nil {
				return err
			}
		}
		out, err = loadAgentThreadTx(ctx, tx, userID, threadID)
		return err
	})
	return out, released, err
}
