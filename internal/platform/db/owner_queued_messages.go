package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	OpConversationMessage = "conversation.message"
	OpBotMessage          = "bot.message"
	OpBotJob              = "bot.job"
	OpBotAutomation       = "bot.automation"
	OpBotDelegate         = "bot.delegate"
	OpBotAnswer           = "bot.answer"

	MaxQueuedMessageArgs        = 64 << 10
	MaxQueuedAttachmentBytes    = 64 << 20
	MaxQueuedMessageAttachments = 10
	maxQueuedMessages           = 100
	maxQueuedAttachmentsBytes   = 256 << 20
	queuedMessageKeep           = 14 * 24 * time.Hour
	looseAttachmentKeep         = 24 * time.Hour

	AccountTopicQueue = "queued_message"
)

var (
	ErrQueueFull  = errors.New("too much is waiting for this account's computers")
	ErrQueueTaken = errors.New("the computer has already started on that message")
	ErrBotBusy    = errors.New("this conversation already has an active job")

	ErrWrongComputer   = errors.New("the bot lives on another computer")
	ErrComputerOffline = errors.New("the bot's computer is offline")
	ErrNotForBots      = errors.New("a bot's message can't go to another computer")
)

var validQueuedOps = map[string]bool{
	OpConversationMessage: true,
	OpBotMessage:          true,
	OpBotJob:              true,
	OpBotAutomation:       true,
	OpBotDelegate:         true,
	OpBotAnswer:           true,
}

var validQueueOriginKinds = map[string]bool{
	"user": true, "automation": true, "bot": true,
}

func ValidQueuedOp(op string) bool { return validQueuedOps[op] }

type QueuedMessage struct {
	ID             string     `json:"id"`
	SessionID      string     `json:"session_id"`
	BotID          string     `json:"bot_id,omitempty"`
	TargetDeviceID string     `json:"target_device_id"`
	FromDeviceID   string     `json:"from_device_id"`
	FromJKT        string     `json:"from_jkt"`
	Op             string     `json:"op"`
	Args           string     `json:"args"`
	Proof          string     `json:"proof"`
	State          string     `json:"state"`
	Refusal        string     `json:"refusal,omitempty"`
	LastSignOfLife *time.Time `json:"last_sign_of_life,omitempty"`
	OriginKind     string     `json:"origin_kind"`
	OriginBotID    string     `json:"origin_bot_id,omitempty"`
	CardVersion    int64      `json:"card_version,omitempty"`
	InterruptNow   bool       `json:"interrupt_now,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	// ComputerOnline says that the computer is connected as the message is sent. A Bot's chat is read-only when it isn't.
	ComputerOnline bool `json:"-"`
	exchangeID     string
}

// SessionBinding is the device and the key a signed-in session is bound to.
type SessionBinding struct {
	DeviceID, Client, JKT string
}

func (db *Database) SessionBinding(ctx context.Context, userID, sessionHash string) (SessionBinding, error) {
	var bound SessionBinding
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT COALESCE(device_id,''),client,dpop_jkt FROM sessions
			WHERE token_hash=$1 AND user_id=$2 AND expires_at>now()`, sessionHash, userID).Scan(&bound.DeviceID, &bound.Client, &bound.JKT)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return bound, ErrOwnerSyncForbidden
	}
	return bound, err
}

// ConfirmedDeviceBackgroundJKT returns the pinned background_jkt for a confirmed,
// non-revoked device belonging to userID (used to verify host-signed bot.delegate and bot.answer entries).
func (db *Database) ConfirmedDeviceBackgroundJKT(ctx context.Context, userID, deviceID string) (string, error) {
	var jkt string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT COALESCE(background_jkt,'')
			FROM account_devices
			WHERE user_id=$1 AND device_id=$2 AND confirmed_at IS NOT NULL AND revoked_at IS NULL`,
			userID, deviceID).Scan(&jkt)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrDeviceNotConfirmed
	}
	return strings.TrimSpace(jkt), err
}

func queueLockTx(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('owner_queued_messages:' || $1, 0))`, userID)
	return err
}

// queueWithRunsLockTx is for what looks at runs and the queue together. A stop takes both in the same order.
func queueWithRunsLockTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
		return err
	}
	return queueLockTx(ctx, tx, userID)
}

func queueChangedTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicQueue, ID: sessionID})
}

// dropStaleQueueTx removes waiting messages nobody will run while preserving 'taken' entries for the entire job lifetime.
func dropStaleQueueTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_messages q WHERE owner_user_id=$1 AND (
		(state<>'taken' AND created_at < now()-make_interval(secs => $2))
		OR NOT EXISTS (SELECT 1 FROM account_devices d WHERE d.user_id=$1 AND d.device_id=q.target_device_id AND d.revoked_at IS NULL)
		OR (state<>'taken' AND NOT EXISTS (SELECT 1 FROM sessions s
			WHERE s.user_id=$1 AND s.dpop_jkt=q.from_jkt AND s.device_id=q.from_device_id AND s.expires_at>now())
			AND NOT EXISTS (SELECT 1 FROM account_devices d
			WHERE d.user_id=$1 AND d.device_id=q.from_device_id AND d.background_jkt=q.from_jkt
				AND d.confirmed_at IS NOT NULL AND d.revoked_at IS NULL)))`,
		userID, queuedMessageKeep.Seconds()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_attachments
		WHERE owner_user_id=$1 AND message_id IS NULL AND created_at < now()-make_interval(secs => $2)`,
		userID, looseAttachmentKeep.Seconds())
	return err
}

// PutQueuedAttachment keeps a file until the message it goes with is sent.
func (db *Database) PutQueuedAttachment(ctx context.Context, userID, id, sha256 string, data []byte) error {
	if len(data) == 0 || len(data) > MaxQueuedAttachmentBytes {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := queueLockTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := dropStaleQueueTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO owner_queued_attachments(id,owner_user_id,sha256,byte_size,data)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT (owner_user_id,id) DO NOTHING`, id, userID, sha256, len(data), Bytes(data)); err != nil {
			return err
		}
		var kept string
		var used int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sha256) FILTER (WHERE id=$2),''),COALESCE(SUM(byte_size),0)
			FROM owner_queued_attachments WHERE owner_user_id=$1`, userID, id).Scan(&kept, &used); err != nil {
			return err
		}
		if kept != sha256 {
			return ErrOwnerSyncConflict
		}
		if used > maxQueuedAttachmentsBytes {
			return ErrQueueFull
		}
		return nil
	})
}

func (db *Database) QueuedAttachment(ctx context.Context, userID, id string) ([]byte, error) {
	var data []byte
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT data FROM owner_queued_attachments WHERE owner_user_id=$1 AND id=$2`, userID, id).Scan(&data)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	return data, err
}

func requireTargetDeviceAllowedTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	var confirmed, revoked bool
	err := tx.QueryRowContext(ctx, `SELECT confirmed_at IS NOT NULL, revoked_at IS NOT NULL
		FROM account_devices WHERE user_id=$1 AND device_id=$2`, userID, deviceID).Scan(&confirmed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOwnerSyncNotFound
	}
	if err != nil {
		return err
	}
	if revoked {
		return ErrDeviceNotConfirmed
	}
	if !confirmed {
		var anyConfirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices
			WHERE user_id=$1 AND confirmed_at IS NOT NULL AND revoked_at IS NULL)`, userID).Scan(&anyConfirmed); err != nil {
			return err
		}
		if anyConfirmed {
			return ErrDeviceNotConfirmed
		}
	}
	return nil
}

// QueueMessage keeps a signed message for its computer. Sending the same one again changes nothing.
func (db *Database) QueueMessage(ctx context.Context, userID string, message QueuedMessage, attachments []string) error {
	if !ValidQueuedOp(message.Op) {
		return ErrOwnerSyncInvalid
	}
	originKind := strings.TrimSpace(message.OriginKind)
	if originKind == "" {
		originKind = "user"
	}
	if !validQueueOriginKinds[originKind] || len(message.BotID) > 128 || len(message.OriginBotID) > 128 {
		return ErrOwnerSyncInvalid
	}
	// The Bot is named in what the device signed. An answer to a chat that asked names none.
	if (message.Op == OpBotMessage || message.Op == OpBotDelegate || message.Op == OpBotAnswer) &&
		((message.BotID == "" && message.Op != OpBotAnswer) || message.BotID != QueuedMessageBotID([]byte(message.Args))) {
		return ErrOwnerSyncInvalid
	}
	if message.Op == OpBotDelegate || message.Op == OpBotAnswer {
		message.exchangeID = queuedMessageExchangeID([]byte(message.Args))
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := queueWithRunsLockTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := dropStaleQueueTx(ctx, tx, userID); err != nil {
			return err
		}
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_queued_messages WHERE owner_user_id=$1 AND id=$2)`,
			userID, message.ID).Scan(&known); err != nil || known {
			return err
		}
		if err := requireTargetDeviceAllowedTx(ctx, tx, userID, message.TargetDeviceID); err != nil {
			return err
		}
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM owner_agent_sessions WHERE id=$1`, message.SessionID).Scan(&owner)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// Bot conversations reach the server with their first turn; ordinary conversations exist first.
			if message.Op == OpConversationMessage {
				return ErrOwnerSyncNotFound
			}
		case err != nil:
			return err
		case owner != userID:
			return ErrOwnerSyncNotFound
		}
		botID := strings.TrimSpace(message.BotID)
		if botID != "" {
			var botOwner, computer string
			if err := tx.QueryRowContext(ctx, `SELECT owner_user_id,COALESCE(default_device_id,'') FROM owner_bots
				WHERE id=$1 AND archived_at IS NULL`, botID).Scan(&botOwner, &computer); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrOwnerSyncNotFound
				}
				return err
			}
			if botOwner != userID {
				return ErrOwnerSyncForbidden
			}
			switch message.Op {
			case OpBotMessage:
				if computer != message.TargetDeviceID {
					return ErrWrongComputer
				}
				if !message.ComputerOnline {
					return ErrComputerOffline
				}
				if err := noteBotMessageTx(ctx, tx, userID, botID, message.SessionID, message.Args); err != nil {
					return err
				}
			case OpBotDelegate, OpBotAnswer:
				// Work never moves to another computer, and waits here if the chosen computer is offline.
				if computer != "" && computer != message.TargetDeviceID {
					return ErrWrongComputer
				}
				if message.Op == OpBotDelegate {
					if err := requireQueuedExchangeTx(ctx, tx, userID, message.exchangeID); err != nil {
						return err
					}
				}
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO owner_queued_messages
			(id,owner_user_id,session_id,bot_id,target_device_id,from_device_id,from_jkt,op,args,proof,origin_kind,origin_bot_id,card_version,interrupt_now,exchange_id)
			VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT (owner_user_id,id) DO NOTHING`,
			message.ID, userID, message.SessionID, botID, message.TargetDeviceID, message.FromDeviceID, message.FromJKT,
			message.Op, message.Args, message.Proof, originKind, strings.TrimSpace(message.OriginBotID), message.CardVersion, message.InterruptNow, message.exchangeID)
		if err != nil {
			return err
		}
		if added, err := result.RowsAffected(); err != nil || added == 0 {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE owner_queued_attachments SET message_id=$2
			WHERE owner_user_id=$1 AND id=ANY($3) AND message_id IS NULL`, userID, message.ID, pq.Array(attachments))
		if err != nil {
			return err
		}
		if found, err := result.RowsAffected(); err != nil {
			return err
		} else if found != int64(len(attachments)) {
			return ErrOwnerSyncInvalid
		}
		var waiting int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM owner_queued_messages WHERE owner_user_id=$1`, userID).Scan(&waiting); err != nil {
			return err
		}
		if waiting > maxQueuedMessages {
			return ErrQueueFull
		}
		return queueChangedTx(ctx, tx, userID, message.SessionID)
	})
}

const queuedMessageColumns = `id,session_id,COALESCE(bot_id,''),target_device_id,from_device_id,from_jkt,op,args,proof,
	state,refusal,last_sign_of_life,origin_kind,origin_bot_id,card_version,interrupt_now,created_at,exchange_id`

func scanQueuedMessage(scanner interface{ Scan(...any) error }) (QueuedMessage, error) {
	var (
		m    QueuedMessage
		life sql.NullTime
	)
	err := scanner.Scan(&m.ID, &m.SessionID, &m.BotID, &m.TargetDeviceID, &m.FromDeviceID, &m.FromJKT,
		&m.Op, &m.Args, &m.Proof, &m.State, &m.Refusal, &life,
		&m.OriginKind, &m.OriginBotID, &m.CardVersion, &m.InterruptNow, &m.CreatedAt, &m.exchangeID)
	if life.Valid {
		t := life.Time
		m.LastSignOfLife = &t
	}
	return m, err
}

// ListQueuedMessages reads waiting and active messages. When targetDeviceID is non-empty,
// waiting entries targeted at other (possibly offline) devices are skipped so they never block runnable work.
func (db *Database) ListQueuedMessages(ctx context.Context, userID, sessionID, targetDeviceID string, botIDFilter ...string) ([]QueuedMessage, error) {
	botID := ""
	if len(botIDFilter) > 0 {
		botID = strings.TrimSpace(botIDFilter[0])
	}
	messages := []QueuedMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := dropStaleQueueTx(ctx, tx, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+queuedMessageColumns+`
			FROM owner_queued_messages
			WHERE owner_user_id=$1
			  AND ($2='' OR session_id=$2)
			  AND ($3='' OR target_device_id=$3)
			  AND ($4='' OR bot_id=$4)
			ORDER BY interrupt_now DESC, "position", id`, userID, sessionID, targetDeviceID, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanQueuedMessage(rows)
			if err != nil {
				return err
			}
			messages = append(messages, m)
		}
		return rows.Err()
	})
	return messages, err
}

func (db *Database) changeQueued(ctx context.Context, userID, id string, change func(tx *sql.Tx, message QueuedMessage) error) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := queueWithRunsLockTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := dropStaleQueueTx(ctx, tx, userID); err != nil {
			return err
		}
		message, err := scanQueuedMessage(tx.QueryRowContext(ctx, `SELECT `+queuedMessageColumns+` FROM owner_queued_messages
			WHERE owner_user_id=$1 AND id=$2 FOR UPDATE`, userID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if err := change(tx, message); err != nil {
			return err
		}
		return queueChangedTx(ctx, tx, userID, message.SessionID)
	})
}

// QueuedMessageSession reads the conversation a signed message names.
func QueuedMessageSession(args []byte) string {
	var named struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(args, &named) != nil || len(named.Session) > 128 {
		return ""
	}
	return named.Session
}

// QueuedMessageBotID reads the optional bot_id embedded inside signed args.
func QueuedMessageBotID(args []byte) string {
	var named struct {
		BotID string `json:"bot_id"`
	}
	if json.Unmarshal(args, &named) != nil || len(named.BotID) > 128 {
		return ""
	}
	return strings.TrimSpace(named.BotID)
}

// queuedMessageExchangeID reads which exchange signed args hand over or answer.
func queuedMessageExchangeID(args []byte) string {
	var named struct {
		ExchangeID string `json:"exchange_id"`
	}
	if json.Unmarshal(args, &named) != nil || len(named.ExchangeID) > 128 {
		return ""
	}
	return strings.TrimSpace(named.ExchangeID)
}
