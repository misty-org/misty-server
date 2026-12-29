package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	// AccountTopicBotConversations says that one of the owner's conversations with a Bot changed. Its ID is the conversation's.
	AccountTopicBotConversations = "bot_conversations"

	maxBotConversationTitle = 120
	maxBotConversationsList = 500
)

// BotConversation is what the owner and a Bot talk about. A Bot has one, the thread its record names, and one more for
// each group it is in. Its ID is also the session of its turns and its queue.
type BotConversation struct {
	ID    string `json:"id"`
	BotID string `json:"bot_id"`
	// GroupID is the group of Bots it belongs to, if any. The Bot's reports are posted there.
	GroupID    string     `json:"group_id,omitempty"`
	Title      string     `json:"title"`
	LastText   string     `json:"last_text"`
	LastFrom   string     `json:"last_from"`
	LastAt     time.Time  `json:"last_at"`
	Unread     bool       `json:"unread"`
	State      string     `json:"state"`
	CreatedAt  time.Time  `json:"created_at"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

func botConversationsTx(ctx context.Context, tx *sql.Tx, userID, id string) ([]BotConversation, error) {
	found := []BotConversation{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var c BotConversation
		err := rows.Scan(&c.ID, &c.BotID, &c.GroupID, &c.Title, &c.LastText, &c.LastFrom, &c.LastAt, &c.Unread, &c.State, &c.CreatedAt, &c.ArchivedAt)
		found = append(found, c)
		return err
	}, `SELECT c.id,c.bot_id,c.group_id,c.title,c.last_text,c.last_from,c.last_at,
			c.last_from='bot' AND c.last_at>COALESCE(c.read_at,'-infinity'),
			CASE WHEN EXISTS(SELECT 1 FROM owner_bot_questions q WHERE q.owner_user_id=c.owner_user_id AND q.session_id=c.id
					AND q.state='pending' AND q.expires_at>now())
				OR EXISTS(SELECT 1 FROM owner_bot_jobs j WHERE j.owner_user_id=c.owner_user_id AND j.session_id=c.id AND j.state='waiting') THEN 'waiting'
			WHEN EXISTS(SELECT 1 FROM owner_bot_jobs j WHERE j.owner_user_id=c.owner_user_id AND j.session_id=c.id
				AND j.state IN ('queued','running')) THEN 'working'
			WHEN (SELECT j.state IN ('failed','stuck','interrupted') AND j.seen_at IS NULL FROM owner_bot_jobs j
				WHERE j.owner_user_id=c.owner_user_id AND j.session_id=c.id ORDER BY j.created_at DESC LIMIT 1) THEN 'failed'
			ELSE 'idle' END,
			c.created_at,c.archived_at
		FROM owner_bot_conversations c WHERE c.owner_user_id=$1 AND ($2='' OR c.id=$2)
		ORDER BY c.last_at DESC,c.id LIMIT $3`, userID, id, maxBotConversationsList)
	return found, err
}

func (db *Database) BotConversations(ctx context.Context, userID string) ([]BotConversation, error) {
	var out []BotConversation
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = botConversationsTx(ctx, tx, userID, "")
		return err
	})
	return out, err
}

func botConversationTx(ctx context.Context, tx *sql.Tx, userID, id string) (*BotConversation, error) {
	found, err := botConversationsTx(ctx, tx, userID, id)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, ErrOwnerSyncNotFound
	}
	return &found[0], nil
}

// ensureBotConversationTx makes a conversation unless it is there. One that is another Bot's is refused.
func ensureBotConversationTx(ctx context.Context, tx *sql.Tx, userID, botID, id, title string) error {
	if id == "" || len(id) > 128 {
		return ErrOwnerSyncInvalid
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO owner_bot_conversations(owner_user_id,id,bot_id,title) VALUES($1,$2,$3,$4)
		ON CONFLICT DO NOTHING`, userID, id, botID, clipText(title, maxBotConversationTitle)); err != nil {
		return err
	}
	var holder string
	if err := tx.QueryRowContext(ctx, `SELECT bot_id FROM owner_bot_conversations WHERE owner_user_id=$1 AND id=$2`, userID, id).Scan(&holder); err != nil {
		return err
	}
	if holder != botID {
		return ErrOwnerSyncConflict
	}
	return nil
}

// StartBotConversation answers a Bot's one conversation. There is never a second one, whatever a device asks for.
func (db *Database) StartBotConversation(ctx context.Context, userID, botID string) (*BotConversation, error) {
	var out *BotConversation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT thread_id FROM owner_bots WHERE id=$1 AND owner_user_id=$2 AND archived_at IS NULL`,
			botID, userID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if err := ensureBotConversationTx(ctx, tx, userID, botID, id, ""); err != nil {
			return err
		}
		if out, err = botConversationTx(ctx, tx, userID, id); err != nil {
			return err
		}
		return tellBotConversationTx(ctx, tx, userID, id)
	})
	return out, err
}

// ReadBotConversation takes the mark of something new off a conversation, and its ended jobs off the list of what waits.
func (db *Database) ReadBotConversation(ctx context.Context, userID, id string) (*BotConversation, error) {
	var out *BotConversation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_conversations SET read_at=now() WHERE owner_user_id=$1 AND id=$2`, userID, id); err != nil {
			return err
		}
		if err := seenJobsTx(ctx, tx, userID, id, ""); err != nil {
			return err
		}
		var err error
		if out, err = botConversationTx(ctx, tx, userID, id); err != nil {
			return err
		}
		return tellBotConversationTx(ctx, tx, userID, id)
	})
	return out, err
}

// noteBotMessageTx shows what the owner just wrote as the newest words of its conversation. A message for a conversation
// that is neither the Bot's own nor one of its groups' is refused, so a device can't start a second one.
func noteBotMessageTx(ctx context.Context, tx *sql.Tx, userID, botID, id, args string) error {
	var said struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(args), &said); err != nil {
		return ErrOwnerSyncInvalid
	}
	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_bots WHERE owner_user_id=$1 AND id=$2 AND thread_id=$3)
		OR EXISTS(SELECT 1 FROM owner_bot_conversations WHERE owner_user_id=$1 AND bot_id=$2 AND id=$3 AND group_id<>'')`,
		userID, botID, id).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrOwnerSyncNotFound
	}
	if err := ensureBotConversationTx(ctx, tx, userID, botID, id, ""); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_conversations SET last_text=$3,last_from='you',last_at=now(),read_at=now(),archived_at=NULL
		WHERE owner_user_id=$1 AND id=$2`, userID, id, clipText(said.Text, 280)); err != nil {
		return err
	}
	return tellBotConversationTx(ctx, tx, userID, id)
}

// noteBotAnswerTx shows a finished turn's answer as the newest words, when the turn is one of a Bot's.
func noteBotAnswerTx(ctx context.Context, tx *sql.Tx, userID, sessionID string, turn PutOwnerAgentTurnInput) error {
	said := clipText(readSavedTurn(turn.Document, nil, false).Said, 280)
	if said == "" {
		return nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `UPDATE owner_bot_conversations SET last_text=$3,last_from='bot',last_at=now()
		WHERE owner_user_id=$1 AND id=$2 RETURNING id`, userID, sessionID, said).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return tellBotConversationTx(ctx, tx, userID, id)
}

func tellBotConversationTx(ctx context.Context, tx *sql.Tx, userID, id string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotConversations, ID: id})
}

// moveBotTx follows a Bot to its new computer: its schedules go along, and what waited for the old one is handed back.
func moveBotTx(ctx context.Context, tx *sql.Tx, bot *OwnerBot) error {
	if bot.DefaultDeviceID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automations SET device_id=$3,revision=revision+1,updated_at=now()
			WHERE owner_user_id=$1 AND bot_id=$2 AND device_id<>$3`, bot.OwnerUserID, bot.ID, bot.DefaultDeviceID); err != nil {
			return err
		}
	}
	sessions, err := idsTx(ctx, tx, `UPDATE owner_queued_messages SET state='refused',refusal='This Bot lives on another computer now.'
		WHERE owner_user_id=$1 AND bot_id=$2 AND op=$4 AND state='waiting' AND target_device_id<>$3 RETURNING session_id`,
		bot.OwnerUserID, bot.ID, bot.DefaultDeviceID, OpBotMessage)
	if err != nil {
		return err
	}
	for _, sessionID := range sessions {
		if err := queueChangedTx(ctx, tx, bot.OwnerUserID, sessionID); err != nil {
			return err
		}
	}
	return nil
}
