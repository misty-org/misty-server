package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/misty-org/misty-server/internal/seals"
)

const (
	MaxAgentThreadMetaBytes     = 8 << 10
	MaxAgentMessageBytes        = 64 << 10
	MaxAgentTurnBytes           = 4 << 20
	MaxAgentSessionBytes        = 256 << 10
	MaxAgentThreadMembers       = 100
	DefaultAgentMessagePage     = 50
	MaxAgentMessagePage         = 100
	maxAgentPinsPerThread       = 50
	maxAgentClientNonceRunes    = 128
	agentRealtimeInstancePrefix = "misty-realtime:"
)

var (
	ErrAgentNotRunner    = errors.New("this connection doesn't hold the thread's run")
	ErrAgentTurnStored   = errors.New("this run already stored its turn")
	ErrAgentThreadBusy   = errors.New("a turn is running in this thread")
	ErrAgentNotNext      = errors.New("another message waits ahead of this one")
	ErrAgentNoConnection = errors.New("the run needs one of your live connections")
	ErrAgentSenderOnline = errors.New("the message's sender is online to run it")
	ErrAgentMainThread   = errors.New("a channel's main thread stays open")
	ErrAgentImporting    = errors.New("this thread is still being moved from a computer")
	ErrAgentNotImporting = errors.New("this thread takes no import")
	ErrAgentFolderExists = errors.New("this thread already has a folder")
)

type AgentSessionStaleError struct{ Version int64 }

func (e AgentSessionStaleError) Error() string { return "the thread's session moved on" }

type AgentConnections interface {
	Live(userID, connectionID string) bool
	UserLive(userID string) bool
	Holder(connectionID string) (local bool, live bool)
}

type AgentThread struct {
	ID             string    `json:"id"`
	SpaceID        string    `json:"space_id"`
	ConversationID string    `json:"conversation_id"`
	MakerUserID    string    `json:"maker_user_id"`
	Main           bool      `json:"main"`
	Open           bool      `json:"open"`
	Imported       bool      `json:"imported"`
	Importing      bool      `json:"importing"`
	Epoch          *int64    `json:"epoch"`
	Sealed         []byte    `json:"sealed"`
	SessionVersion int64     `json:"session_version"`
	LastSeq        int64     `json:"last_seq"`
	ReadSeq        int64     `json:"read_seq"`
	LeaseUserID    *string   `json:"lease_user_id"`
	Queued         int       `json:"queued"`
	Members        []string  `json:"members"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type AgentThreadInput struct {
	Open     bool
	Imported bool
	Members  []string
	Epoch    int64
	Sealed   []byte
}

type AgentThreadPatch struct {
	Open   *bool
	Epoch  *int64
	Sealed []byte
}

type agentChannel struct {
	spaceID, conversationID, projectID string
	canSend, manage, pins              bool
}

type agentThreadRow struct {
	id, makerID                     string
	main, open, imported, importing bool
}

func ChannelSealedEpoch(epoch int64, sealed []byte, limit int) (uint64, error) {
	got, ok := seals.ChannelEpoch(sealed)
	if !ok || epoch < 0 || got != uint64(epoch) || len(sealed) > limit {
		return 0, ErrSpaceInvalid
	}
	return got, nil
}

func cleanAgentNonce(nonce string) (string, error) {
	if nonce == "" || nonce != strings.TrimSpace(nonce) || len([]rune(nonce)) > maxAgentClientNonceRunes {
		return "", ErrSpaceInvalid
	}
	return nonce, nil
}

func hiddenAsNotFound(err error) error {
	if errors.Is(err, ErrProjectNotFound) {
		return ErrSpaceNotFound
	}
	return err
}

func agentChannelTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) (*agentChannel, error) {
	permissions, kind, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return nil, err
	}
	if kind != ChannelKindAgent || !permissions.Has(PermissionMessagesRead) {
		return nil, ErrSpaceNotFound
	}
	channel := &agentChannel{spaceID: spaceID, conversationID: conversationID}
	err = tx.QueryRowContext(ctx, `SELECT a.project_id FROM space_conversations c
		JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
		WHERE c.id=$1 AND c.space_id=$2`, conversationID, spaceID).Scan(&channel.projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := projectMemberTx(ctx, tx, channel.projectID, userID); err != nil {
		return nil, hiddenAsNotFound(err)
	}
	channel.canSend = permissions.Has(PermissionMessagesWrite)
	channel.manage = permissions.Has(PermissionChannelsManage)
	channel.pins = permissions.Has(PermissionMessagesManage)
	return channel, nil
}

func agentThreadAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, threadID string, lock bool) (*agentChannel, *agentThreadRow, error) {
	channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return nil, nil, err
	}
	query := `SELECT id,maker_user_id,main,open,imported,imported AND import_done_at IS NULL FROM space_agent_threads WHERE id=$1 AND channel_id=$2`
	if lock {
		query += ` FOR UPDATE`
	}
	thread := &agentThreadRow{}
	err = tx.QueryRowContext(ctx, query, threadID, conversationID).Scan(&thread.id, &thread.makerID, &thread.main, &thread.open,
		&thread.imported, &thread.importing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if !thread.open && thread.makerID != userID {
		var member bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_thread_members WHERE thread_id=$1 AND user_id=$2)`,
			threadID, userID).Scan(&member); err != nil {
			return nil, nil, err
		}
		if !member {
			return nil, nil, ErrSpaceNotFound
		}
	}
	return channel, thread, nil
}

func agentThreadPlaceTx(ctx context.Context, tx *sql.Tx, threadID string) (string, string, error) {
	var spaceID, conversationID string
	err := tx.QueryRowContext(ctx, `SELECT space_id,channel_id FROM space_agent_threads WHERE id=$1`, threadID).Scan(&spaceID, &conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrSpaceNotFound
	}
	return spaceID, conversationID, err
}

func agentThreadReadersTx(ctx context.Context, tx *sql.Tx, threadID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sm.user_id FROM space_agent_threads t
		JOIN space_members sm ON sm.space_id=t.space_id
		WHERE t.id=$1 AND misty_can_read_space_conversation(t.channel_id, sm.user_id)
		  AND (t.open OR sm.user_id=t.maker_user_id OR EXISTS(SELECT 1 FROM space_agent_thread_members m
		       WHERE m.thread_id=t.id AND m.user_id=sm.user_id))
		ORDER BY sm.user_id`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	readers := []string{}
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		readers = append(readers, userID)
	}
	return readers, rows.Err()
}

func (db *Database) AgentThreadReaders(ctx context.Context, threadID string) ([]string, error) {
	var readers []string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		readers, err = agentThreadReadersTx(ctx, tx, threadID)
		return err
	})
	return readers, err
}

func createMainAgentThreadTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, makerID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,maker_user_id,main,open)
		VALUES($1,$2,$3,$4,TRUE,TRUE)`, "agent_thread_"+uuid.NewString(), spaceID, conversationID, makerID)
	return err
}

func recordAgentThreadEventTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, actorID, eventType, threadID string, fields map[string]any) error {
	payload := map[string]any{"conversation_id": channel.conversationID, "thread_id": threadID}
	for key, value := range fields {
		payload[key] = value
	}
	_, err := recordSpaceEventTx(ctx, tx, channel.spaceID, actorID, eventType, threadID, payload)
	return err
}

func agentThreadColumns(alias string) string {
	return alias + `.id,` + alias + `.space_id,` + alias + `.channel_id,` + alias + `.maker_user_id,` + alias + `.main,` + alias + `.open,` +
		alias + `.epoch,` + alias + `.sealed,` + alias + `.session_version,` + alias + `.last_seq,` + alias + `.created_at,` + alias + `.updated_at`
}

func scanAgentThread(row interface{ Scan(...any) error }, thread *AgentThread, extra ...any) error {
	return row.Scan(append([]any{&thread.ID, &thread.SpaceID, &thread.ConversationID, &thread.MakerUserID, &thread.Main, &thread.Open,
		&thread.Epoch, &thread.Sealed, &thread.SessionVersion, &thread.LastSeq, &thread.CreatedAt, &thread.UpdatedAt}, extra...)...)
}

func loadAgentThreadTx(ctx context.Context, tx *sql.Tx, userID, threadID string) (AgentThread, error) {
	thread := AgentThread{Members: []string{}}
	err := scanAgentThread(tx.QueryRowContext(ctx, `SELECT `+agentThreadColumns("t")+`,
		COALESCE((SELECT read_seq FROM space_agent_thread_reads r WHERE r.thread_id=t.id AND r.user_id=$2),0),
		(SELECT user_id FROM space_agent_leases l WHERE l.thread_id=t.id),
		(SELECT count(*) FROM space_agent_queue q WHERE q.thread_id=t.id),
		COALESCE((SELECT array_agg(m.user_id ORDER BY m.user_id) FROM space_agent_thread_members m WHERE m.thread_id=t.id AND NOT t.open),'{}'),
		t.imported, t.imported AND t.import_done_at IS NULL
		FROM space_agent_threads t WHERE t.id=$1`, threadID, userID), &thread,
		&thread.ReadSeq, &thread.LeaseUserID, &thread.Queued, pq.Array(&thread.Members), &thread.Imported, &thread.Importing)
	return thread, err
}

func (db *Database) AgentThreads(ctx context.Context, userID, spaceID, conversationID string) ([]AgentThread, error) {
	threads := []AgentThread{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id FROM space_agent_threads t WHERE t.channel_id=$1
			AND (t.open OR t.maker_user_id=$2 OR EXISTS(SELECT 1 FROM space_agent_thread_members m WHERE m.thread_id=t.id AND m.user_id=$2))
			ORDER BY t.main DESC, t.created_at, t.id`, conversationID, userID)
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			thread, err := loadAgentThreadTx(ctx, tx, userID, id)
			if err != nil {
				return err
			}
			threads = append(threads, thread)
		}
		return nil
	})
	return threads, err
}

func (db *Database) CreateAgentThread(ctx context.Context, userID, spaceID, conversationID string, in AgentThreadInput) (AgentThread, error) {
	var out AgentThread
	var epoch *int64
	if in.Sealed != nil {
		if _, err := ChannelSealedEpoch(in.Epoch, in.Sealed, MaxAgentThreadMetaBytes); err != nil {
			return out, err
		}
		epoch = &in.Epoch
	}
	if in.Open && (len(in.Members) > 0 || in.Imported) {
		return out, ErrSpaceInvalid
	}
	members, err := cleanThreadMembers(userID, in.Members)
	if err != nil {
		return out, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !channel.canSend {
			return ErrSpaceForbidden
		}
		if epoch != nil {
			if err := requireWritableEpochTx(ctx, tx, channel.projectID, uint64(*epoch)); err != nil {
				return err
			}
			if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(in.Sealed))); err != nil {
				return err
			}
		}
		if !in.Open {
			if err := requireChannelReadersTx(ctx, tx, conversationID, members); err != nil {
				return err
			}
		}
		id := "agent_thread_" + uuid.NewString()
		var sealedBy *string
		if in.Sealed != nil {
			sealedBy = &userID
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,maker_user_id,open,epoch,sealed,sealed_by,imported)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, spaceID, conversationID, userID, in.Open, epoch, in.Sealed, sealedBy, in.Imported); err != nil {
			return err
		}
		if !in.Open {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_thread_members(thread_id,user_id) SELECT $1,unnest($2::text[])`,
				id, pq.Array(members)); err != nil {
				return err
			}
		}
		if err := syncAgentThreadStorageTx(ctx, tx, spaceID, id, userID); err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.created", id, nil); err != nil {
			return err
		}
		out, err = loadAgentThreadTx(ctx, tx, userID, id)
		return err
	})
	return out, err
}

func (db *Database) UpdateAgentThread(ctx context.Context, userID, spaceID, conversationID, threadID string, patch AgentThreadPatch) (AgentThread, error) {
	var out AgentThread
	if (patch.Sealed == nil) != (patch.Epoch == nil) {
		return out, ErrSpaceInvalid
	}
	if patch.Sealed != nil {
		if _, err := ChannelSealedEpoch(*patch.Epoch, patch.Sealed, MaxAgentThreadMetaBytes); err != nil {
			return out, err
		}
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if thread.makerID != userID && !channel.manage {
			return ErrSpaceForbidden
		}
		before, err := agentThreadReadersTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if patch.Open != nil && *patch.Open != thread.open {
			if thread.main {
				return ErrAgentMainThread
			}
			if thread.importing {
				return ErrAgentImporting
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET open=$2,updated_at=now() WHERE id=$1`, threadID, *patch.Open); err != nil {
				return err
			}
			if !*patch.Open {
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_thread_members(thread_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
					threadID, thread.makerID); err != nil {
					return err
				}
			}
		}
		if patch.Sealed != nil {
			if err := requireWritableEpochTx(ctx, tx, channel.projectID, uint64(*patch.Epoch)); err != nil {
				return err
			}
			var previous int64
			var previousBy sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(octet_length(sealed),0),sealed_by FROM space_agent_threads WHERE id=$1`, threadID).
				Scan(&previous, &previousBy); err != nil {
				return err
			}
			if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(patch.Sealed))-previous); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET epoch=$2,sealed=$3,sealed_by=$4,updated_at=now() WHERE id=$1`,
				threadID, *patch.Epoch, patch.Sealed, userID); err != nil {
				return err
			}
			if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, userID); err != nil {
				return err
			}
			if previousBy.Valid && previousBy.String != userID {
				if err := syncAgentThreadStorageTx(ctx, tx, spaceID, threadID, previousBy.String); err != nil {
					return err
				}
			}
		}
		after, err := agentThreadReadersTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.updated", threadID,
			map[string]any{"removed_user_ids": removedReaders(before, after)}); err != nil {
			return err
		}
		out, err = loadAgentThreadTx(ctx, tx, userID, threadID)
		return err
	})
	return out, err
}
