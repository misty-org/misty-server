package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const (
	// AccountTopicWaiting says that something new waits for the owner, or no longer does. Its ID is the item's.
	AccountTopicWaiting = "waiting"

	maxWaitingJobs = 100
)

// WaitingItem is something the owner should look at: a question of any run, or a Bot's job that ended.
type WaitingItem struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	BotID string `json:"bot_id"`
	RunID string `json:"run_id"`
	// ConversationID is empty when an ordinary agent asks. SessionID is its chat then.
	ConversationID string            `json:"conversation_id"`
	SessionID      string            `json:"session_id"`
	Title          string            `json:"title"`
	Detail         string            `json:"detail"`
	CreatedAt      time.Time         `json:"created_at"`
	Question       *OwnerBotQuestion `json:"question,omitempty"`
}

// rowWith reads what a query has after the columns of something known.
type rowWith struct {
	row  interface{ Scan(...any) error }
	more []any
}

func (r rowWith) Scan(dest ...any) error { return r.row.Scan(append(dest, r.more...)...) }

func (db *Database) Waiting(ctx context.Context, userID string) ([]WaitingItem, error) {
	items := []WaitingItem{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			item := WaitingItem{Kind: "question"}
			question, err := scanOwnerBotQuestion(rowWith{rows, []any{&item.ConversationID, &item.Detail}})
			if err != nil {
				return err
			}
			if question.Kind == "sign_in" {
				item.Kind = "sign_in"
			}
			item.ID, item.BotID, item.RunID, item.SessionID = question.ID, question.BotID, question.RunID, question.SessionID
			item.Title, item.CreatedAt, item.Question = question.Summary, question.CreatedAt, question
			items = append(items, item)
			return nil
		}, `SELECT `+ownerBotQuestionColumns+`,
				COALESCE((SELECT c.id FROM owner_bot_conversations c WHERE c.owner_user_id=$1 AND c.id=owner_bot_questions.session_id),''),
				COALESCE((SELECT r.title FROM owner_runs r WHERE r.owner_user_id=$1 AND r.id=owner_bot_questions.run_id),'')
			FROM owner_bot_questions WHERE owner_user_id=$1 AND state='pending' AND expires_at>now()
			ORDER BY created_at DESC,id LIMIT $2`, userID, maxQuestionsShown); err != nil {
			return err
		}
		// The owner stopped a stopped job, and another Bot hears about the job it asked for.
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var item WaitingItem
			var report []byte
			var reason string
			if err := rows.Scan(&item.ID, &item.Kind, &item.BotID, &item.SessionID, &item.ConversationID, &item.Title, &report, &reason, &item.CreatedAt); err != nil {
				return err
			}
			var said struct {
				Done string `json:"done"`
			}
			// A report is the Bot's own words, so one in another shape only shows less.
			_ = json.Unmarshal(report, &said)
			item.RunID, item.Detail = item.ID, clipText(said.Done, 280)
			if item.Detail == "" {
				item.Detail = reason
			}
			items = append(items, item)
			return nil
		}, `SELECT j.id,CASE WHEN j.state='completed' THEN 'finished' ELSE 'failed' END,j.bot_id,j.session_id,COALESCE(c.id,''),j.title,
				j.report_json,j.stop_reason,COALESCE(j.finished_at,j.updated_at)
			FROM owner_bot_jobs j LEFT JOIN owner_bot_conversations c ON c.owner_user_id=j.owner_user_id AND c.id=j.session_id
			WHERE j.owner_user_id=$1 AND j.seen_at IS NULL AND j.state IN ('completed','failed','stuck','interrupted') AND j.origin_kind<>'bot'
			ORDER BY j.finished_at DESC NULLS LAST,j.id LIMIT $2`, userID, maxWaitingJobs)
	})
	return items, err
}

// SeenWaiting takes a job that ended off the list. A question leaves it by being answered.
func (db *Database) SeenWaiting(ctx context.Context, userID, jobID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_bot_jobs WHERE id=$1 AND owner_user_id=$2)`, jobID, userID).Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrOwnerSyncNotFound
		}
		return seenJobsTx(ctx, tx, userID, "", jobID)
	})
}

// seenJobsTx marks jobs that ended as seen: one, or all of a conversation's.
func seenJobsTx(ctx context.Context, tx *sql.Tx, userID, sessionID, jobID string) error {
	seen, err := idsTx(ctx, tx, `UPDATE owner_bot_jobs SET seen_at=now() WHERE owner_user_id=$1 AND ($2='' OR session_id=$2) AND ($3='' OR id=$3)
		AND seen_at IS NULL AND state NOT IN ('queued','running','waiting') RETURNING id`, userID, sessionID, jobID)
	if err != nil {
		return err
	}
	for _, id := range seen {
		if err := tellJobStateTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

func tellWaitingTx(ctx context.Context, tx *sql.Tx, userID, id string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicWaiting, ID: id})
}

// tellJobStateTx tells the owner's screens that a Bot's job started, waits, goes on, ended or was seen.
func tellJobStateTx(ctx context.Context, tx *sql.Tx, userID, jobID string) error {
	var sessionID string
	if err := tx.QueryRowContext(ctx, `SELECT session_id FROM owner_bot_jobs WHERE id=$1`, jobID).Scan(&sessionID); err != nil {
		return err
	}
	if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotJob, ID: jobID}); err != nil {
		return err
	}
	if err := tellBotConversationTx(ctx, tx, userID, sessionID); err != nil {
		return err
	}
	return tellWaitingTx(ctx, tx, userID, jobID)
}
