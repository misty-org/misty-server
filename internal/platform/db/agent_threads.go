package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxAgentTitleRunes          = 200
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
	ErrAgentNotRunner     = errors.New("this connection doesn't hold the thread's run")
	ErrAgentTurnStored    = errors.New("this run already stored its turn")
	ErrAgentThreadBusy    = errors.New("a turn is running in this thread")
	ErrAgentNotNext       = errors.New("another message waits ahead of this one")
	ErrAgentNoConnection  = errors.New("the run needs one of your live connections")
	ErrAgentSenderOnline  = errors.New("the message's sender is online to run it")
	ErrAgentMainThread    = errors.New("a channel's main thread stays open")
	ErrAgentImporting     = errors.New("this thread is still being moved from a device")
	ErrAgentNotImporting  = errors.New("this thread takes no import")
	ErrAgentFolderExists  = errors.New("this thread already has a folder")
	ErrAgentProjectMember = errors.New("the agent lives in a Project you aren't a member of")
)

type AgentSessionStaleError struct{ Version int64 }

func (e AgentSessionStaleError) Error() string { return "the thread's session moved on" }

type AgentConnections interface {
	Live(userID, connectionID string) bool
	UserLive(userID string) bool
	Holder(connectionID string) (local bool, live bool)
}

type agentChannel struct {
	spaceID, conversationID, projectID          string
	canSend, canComment, manage, pins, outsider bool
}

func (c *agentChannel) sendRefused() error {
	if c.outsider {
		return ErrAgentProjectMember
	}
	return ErrSpaceForbidden
}

func agentProjectOutsiderSQL(projectColumn, userParam string) string {
	return projectColumn + ` IS NOT NULL AND NOT ` + fmt.Sprintf(projectMemberSQL, projectColumn, userParam)
}

func agentProjectMemberTx(ctx context.Context, tx *sql.Tx, userID, projectID string) (bool, error) {
	if projectID == "" {
		return true, nil
	}
	hidden, err := projectHiddenTx(ctx, tx, nil, userID, projectID)
	return !hidden, err
}

func agentProjectOutsiderTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) (bool, error) {
	var outsider bool
	err := tx.QueryRowContext(ctx, `SELECT `+agentProjectOutsiderSQL("a.project_id", "$3")+`
		FROM space_agents a WHERE a.space_id=$1 AND a.agent_id=$2`, spaceID, agentID, userID).Scan(&outsider)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return outsider, err
}

type agentThreadRow struct {
	id, makerID                     string
	main, open, imported, importing bool
}

func cleanAgentTitle(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	title := strings.TrimSpace(*raw)
	if !utf8.ValidString(title) || utf8.RuneCountInString(title) > MaxAgentTitleRunes {
		return nil, ErrSpaceInvalid
	}
	for _, r := range title {
		if unicode.IsControl(r) {
			return nil, ErrSpaceInvalid
		}
	}
	if title == "" {
		return nil, nil
	}
	return &title, nil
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
	if personalChannel(conversationID) {
		return personalChannelTx(ctx, tx, userID, spaceID, conversationID)
	}
	permissions, kind, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return nil, err
	}
	if kind != ChannelKindAgent || !permissions.Has(PermissionMessagesRead) {
		return nil, ErrSpaceNotFound
	}
	channel := &agentChannel{spaceID: spaceID, conversationID: conversationID}
	var runnable bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(a.project_id,''),a.agent_id IS NOT NULL AND (a.visibility='public' OR COALESCE(a.private_viewer_id=$3,FALSE)),
		COALESCE(`+agentProjectOutsiderSQL("a.project_id", "$3")+`,FALSE)
		FROM space_conversations c LEFT JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
		WHERE c.id=$1 AND c.space_id=$2`, conversationID, spaceID, userID).Scan(&channel.projectID, &runnable, &channel.outsider)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	channel.canComment = permissions.Has(PermissionMessagesWrite)
	channel.canSend = runnable && !channel.outsider && channel.canComment
	channel.manage = permissions.Has(PermissionChannelsManage)
	channel.pins = permissions.Has(PermissionMessagesManage)
	return channel, nil
}

func agentThreadAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, threadID string, lock bool) (*agentChannel, *agentThreadRow, error) {
	var channel *agentChannel
	var err error
	if mentionThread(threadID) {
		channel, err = mentionChannelTx(ctx, tx, userID, spaceID, conversationID, threadID)
	} else {
		channel, err = agentChannelTx(ctx, tx, userID, spaceID, conversationID)
	}
	if err != nil {
		return nil, nil, err
	}
	query := `SELECT id,maker_user_id,main,true,imported,imported AND import_done_at IS NULL FROM space_agent_threads WHERE id=$1 AND channel_id=$2 AND space_id=$3`
	if lock {
		query += ` FOR UPDATE`
	}
	thread := &agentThreadRow{}
	err = tx.QueryRowContext(ctx, query, threadID, conversationID, spaceID).Scan(&thread.id, &thread.makerID, &thread.main, &thread.open,
		&thread.imported, &thread.importing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, nil, err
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
		WHERE t.id=$1 AND t.personal_agent_id IS NULL AND CASE WHEN t.general_space_ref IS NOT NULL THEN (`+readsGeneralSQL+`) ELSE misty_can_read_space_conversation(t.channel_id, sm.user_id) END
        UNION ALL SELECT maker_user_id FROM space_agent_threads WHERE id=$1 AND personal_agent_id IS NOT NULL
        ORDER BY 1`, threadID)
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
	id := "agent_thread_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,maker_user_id,main,open)
        VALUES($1,$2,$3,$4,TRUE,TRUE)`, id, spaceID, conversationID, makerID); err != nil {
		return err
	}
	return initializeAgentEnvironmentTx(ctx, tx, spaceID, conversationID, id)
}

func recordAgentThreadEventTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, actorID, eventType, threadID string, fields map[string]any) error {
	payload := map[string]any{"conversation_id": channel.conversationID, "thread_id": threadID}
	for key, value := range fields {
		payload[key] = value
	}
	if personalChannel(channel.conversationID) {
		return personalThreadEventTx(ctx, tx, channel, eventType, threadID, payload)
	}
	_, err := recordSpaceEventTx(ctx, tx, channel.spaceID, actorID, eventType, threadID, payload)
	return err
}

func agentThreadColumns(alias string) string {
	return alias + `.id,` + alias + `.space_id,` + alias + `.channel_id,` + alias + `.maker_user_id,` + alias + `.main,` + alias + `.open,` +
		alias + `.title,` + alias + `.title_by,` + alias + `.session_version,` + alias + `.last_seq,` + alias + `.created_at,` + alias + `.updated_at`
}

func scanAgentThread(row interface{ Scan(...any) error }, thread *AgentThread, extra ...any) error {
	return row.Scan(append([]any{&thread.ID, &thread.SpaceID, &thread.ConversationID, &thread.MakerUserID, &thread.Main, &thread.Open,
		&thread.Title, &thread.TitleBy, &thread.SessionVersion, &thread.LastSeq, &thread.CreatedAt, &thread.UpdatedAt}, extra...)...)
}

func loadAgentThreadTx(ctx context.Context, tx *sql.Tx, userID, threadID string) (AgentThread, error) {
	thread := AgentThread{Members: []string{}}
	err := scanAgentThread(tx.QueryRowContext(ctx, `SELECT `+agentThreadColumns("t")+`,
		COALESCE((SELECT read_seq FROM space_agent_thread_reads r WHERE r.thread_id=t.id AND r.user_id=$2),0),
		l.user_id,COALESCE(pa.revision,env.revision,0) AS environment_revision,COALESCE(env.enabled,pa.id IS NOT NULL) AS environment_enabled,l.message_id,l.turn_id,active.seq,m.sender_user_id,
		(SELECT count(*) FROM space_agent_queue q WHERE q.thread_id=t.id),
		t.imported, t.imported AND t.import_done_at IS NULL, CASE WHEN t.maker_user_id=$2 THEN t.promoted_project_id END
		FROM space_agent_threads t
 LEFT JOIN personal_agent_identities pa ON pa.id=t.personal_agent_id
 LEFT JOIN space_agent_environments env ON env.thread_id=t.id
 LEFT JOIN space_agent_leases l ON l.thread_id=t.id
 LEFT JOIN space_agent_messages active ON active.id=l.turn_id
 LEFT JOIN space_agent_messages m ON m.id=l.message_id
 WHERE t.id=$1`, threadID, userID), &thread,
		&thread.ReadSeq, &thread.LeaseUserID, &thread.EnvironmentRevision, &thread.EnvironmentEnabled, &thread.RunMessageID, &thread.ActiveTurnID, &thread.ActiveTurnSeq, &thread.RunSenderUserID, &thread.Queued, &thread.Imported, &thread.Importing, &thread.PromotedProjectID)
	thread.Open = true
	return thread, err
}

func (db *Database) AgentThreads(ctx context.Context, userID, spaceID, conversationID string) ([]AgentThread, error) {
	threads := []AgentThread{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id FROM space_agent_threads t WHERE t.channel_id=$1 AND t.space_id=$2
			ORDER BY t.main DESC, t.created_at, t.id`, conversationID, spaceID)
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
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return db.createAgentThreadTx(ctx, tx, userID, spaceID, conversationID, in, &out)
	})
	return out, err
}

func cleanIdempotencyKey(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 200 || (raw != "" && trimmed == "") {
		return "", ErrSpaceInvalid
	}
	return trimmed, nil
}

func agentThreadCreateFingerprint(open, imported bool, title *string, members []string) string {
	normalizedMembers := members
	if normalizedMembers == nil {
		normalizedMembers = []string{}
	}
	payload, _ := json.Marshal([]any{open, imported, title, normalizedMembers})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (db *Database) createAgentThreadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string, in AgentThreadInput, out *AgentThread) error {
	if personalChannel(conversationID) {
		return ErrSpaceForbidden
	}
	idempotencyKey, err := cleanIdempotencyKey(in.IdempotencyKey)
	if err != nil {
		return err
	}
	title, err := cleanAgentTitle(in.Title)
	if err != nil {
		return err
	}

	channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return err
	}
	if !channel.canSend {
		return channel.sendRefused()
	}
	fingerprint := ""
	if idempotencyKey != "" {
		fingerprint = agentThreadCreateFingerprint(in.Open, in.Imported, title, in.Members)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`,
			"agent_threads:create:"+userID+":"+spaceID+":"+conversationID+":"+idempotencyKey); err != nil {
			return err
		}
		var storedFingerprint, existingThreadID string
		err := tx.QueryRowContext(ctx,
			`SELECT request_fingerprint,thread_id FROM agent_thread_creation_requests
			 WHERE user_id=$1 AND space_id=$2 AND channel_id=$3 AND idempotency_key=$4`,
			userID, spaceID, conversationID, idempotencyKey).Scan(&storedFingerprint, &existingThreadID)
		if err == nil {
			if storedFingerprint != fingerprint {
				return ErrSpaceConflict
			}
			*out, err = loadAgentThreadTx(ctx, tx, userID, existingThreadID)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var titleBy *string
	if title != nil {
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, int64(len(*title))); err != nil {
			return err
		}
		titleBy = &userID
	}
	id := "agent_thread_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,maker_user_id,open,title,title_by,imported)
			VALUES($1,$2,$3,$4,TRUE,$5,$6,$7)`, id, spaceID, conversationID, userID, title, titleBy, in.Imported); err != nil {
		return err
	}
	if err := initializeAgentEnvironmentTx(ctx, tx, spaceID, conversationID, id); err != nil {
		return err
	}
	if err := syncAgentThreadStorageTx(ctx, tx, spaceID, id, userID); err != nil {
		return err
	}
	if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.created", id, nil); err != nil {
		return err
	}
	if idempotencyKey != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_thread_creation_requests(user_id,space_id,channel_id,idempotency_key,request_fingerprint,thread_id)
			 VALUES($1,$2,$3,$4,$5,$6)`,
			userID, spaceID, conversationID, idempotencyKey, fingerprint, id); err != nil {
			return err
		}
	}
	*out, err = loadAgentThreadTx(ctx, tx, userID, id)
	return err
}

func (db *Database) UpdateAgentThread(ctx context.Context, userID, spaceID, conversationID, threadID string, patch AgentThreadPatch) (AgentThread, error) {
	var out AgentThread
	title, err := cleanAgentTitle(patch.Title)
	if err != nil {
		return out, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		if mentionThread(threadID) || (thread.makerID != userID && !channel.manage) {
			return ErrSpaceForbidden
		}
		before, err := agentThreadReadersTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		if patch.Title != nil {
			var previous int64
			var previousBy sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(octet_length(title),0),title_by FROM space_agent_threads WHERE id=$1`, threadID).
				Scan(&previous, &previousBy); err != nil {
				return err
			}
			var titleBy *string
			size := int64(0)
			if title != nil {
				titleBy, size = &userID, int64(len(*title))
			}
			if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, size-previous); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_threads SET title=$2,title_by=$3,updated_at=now() WHERE id=$1`,
				threadID, title, titleBy); err != nil {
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
