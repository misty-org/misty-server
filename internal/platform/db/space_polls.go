package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	MaxPollQuestionRunes = 300
	MaxPollOptionRunes   = 120
	MaxPollOptions       = 10
	MaxPollDuration      = 30 * 24 * time.Hour
)

type SpacePollOption struct {
	ID        string `json:"id"`
	Position  int    `json:"position"`
	Label     string `json:"label"`
	VoteCount int    `json:"vote_count"`
	VotedByMe bool   `json:"voted_by_me,omitempty"`
}

type SpacePoll struct {
	ID              string            `json:"id"`
	SpaceID         string            `json:"space_id"`
	ConversationID  string            `json:"conversation_id,omitempty"`
	MessageID       string            `json:"message_id"`
	Question        string            `json:"question"`
	AllowMultiple   bool              `json:"allow_multiple"`
	EndsAt          *time.Time        `json:"ends_at,omitempty"`
	ClosedAt        *time.Time        `json:"closed_at,omitempty"`
	Closed          bool              `json:"closed"`
	TotalVotes      int               `json:"total_votes"`
	VoterCount      int               `json:"voter_count"`
	CreatedByUserID string            `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	Options         []SpacePollOption `json:"options"`
}

func loadPollsTx(ctx context.Context, tx *sql.Tx, userID string, messages ...*SpaceMessage) error {
	if len(messages) == 0 {
		return nil
	}
	byMsg := make(map[string]*SpaceMessage, len(messages))
	msgIDs := make([]string, 0, len(messages))
	for _, m := range messages {
		byMsg[m.ID] = m
		msgIDs = append(msgIDs, m.ID)
	}
	polls := make(map[string]*SpacePoll)
	pollIDs := []string{}
	now := time.Now().UTC()
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var p SpacePoll
		var convID, createdBy sql.NullString
		var endsAt, closedAt sql.NullTime
		if err := rows.Scan(&p.ID, &p.SpaceID, &convID, &p.MessageID, &p.Question, &p.AllowMultiple, &endsAt, &closedAt, &createdBy, &p.CreatedAt); err != nil {
			return err
		}
		p.ConversationID = convID.String
		p.CreatedByUserID = createdBy.String
		if endsAt.Valid {
			t := endsAt.Time.UTC()
			p.EndsAt = &t
		}
		if closedAt.Valid {
			t := closedAt.Time.UTC()
			p.ClosedAt = &t
		}
		p.Closed = p.ClosedAt != nil || (p.EndsAt != nil && !p.EndsAt.After(now))
		p.Options = []SpacePollOption{}
		polls[p.ID] = &p
		pollIDs = append(pollIDs, p.ID)
		if m, ok := byMsg[p.MessageID]; ok {
			m.Poll = &p
		}
		return nil
	}, `SELECT id, space_id, conversation_id, message_id, question, allow_multiple, ends_at, closed_at, created_by_user_id, created_at
		FROM space_polls WHERE message_id = ANY($1)`, pq.Array(msgIDs)); err != nil {
		return err
	}
	if len(pollIDs) == 0 {
		return nil
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var pollID string
		var opt SpacePollOption
		if err := rows.Scan(&pollID, &opt.ID, &opt.Position, &opt.Label, &opt.VoteCount, &opt.VotedByMe); err != nil {
			return err
		}
		if p, ok := polls[pollID]; ok {
			p.Options = append(p.Options, opt)
			p.TotalVotes += opt.VoteCount
		}
		return nil
	}, `SELECT o.poll_id, o.id, o.position, o.label,
			COUNT(v.user_id)::int,
			COALESCE(BOOL_OR(v.user_id = $2), false)
		FROM space_poll_options o
		LEFT JOIN space_poll_votes v ON v.option_id = o.id
		WHERE o.poll_id = ANY($1)
		GROUP BY o.poll_id, o.id, o.position, o.label
		ORDER BY o.poll_id, o.position ASC`, pq.Array(pollIDs), userID); err != nil {
		return err
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var pollID string
		var voters int
		if err := rows.Scan(&pollID, &voters); err != nil {
			return err
		}
		if p, ok := polls[pollID]; ok {
			p.VoterCount = voters
		}
		return nil
	}, `SELECT poll_id, COUNT(DISTINCT user_id)::int FROM space_poll_votes WHERE poll_id = ANY($1) GROUP BY poll_id`, pq.Array(pollIDs)); err != nil {
		return err
	}
	return nil
}

func loadPollByIDTx(ctx context.Context, tx *sql.Tx, spaceID, pollID, userID string) (*SpacePoll, string, error) {
	var p SpacePoll
	var convID, createdBy, threadRootID sql.NullString
	var endsAt, closedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT p.id, p.space_id, p.conversation_id, p.message_id, p.question, p.allow_multiple,
		p.ends_at, p.closed_at, p.created_by_user_id, p.created_at, COALESCE(m.thread_root_id,'')
		FROM space_polls p
		JOIN space_messages m ON m.id = p.message_id
		WHERE p.id=$1 AND p.space_id=$2`, pollID, spaceID).
		Scan(&p.ID, &p.SpaceID, &convID, &p.MessageID, &p.Question, &p.AllowMultiple, &endsAt, &closedAt, &createdBy, &p.CreatedAt, &threadRootID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrSpaceNotFound
	}
	if err != nil {
		return nil, "", err
	}
	p.ConversationID = convID.String
	p.CreatedByUserID = createdBy.String
	if endsAt.Valid {
		t := endsAt.Time.UTC()
		p.EndsAt = &t
	}
	if closedAt.Valid {
		t := closedAt.Time.UTC()
		p.ClosedAt = &t
	}
	now := time.Now().UTC()
	p.Closed = p.ClosedAt != nil || (p.EndsAt != nil && !p.EndsAt.After(now))
	p.Options = []SpacePollOption{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var opt SpacePollOption
		if err := rows.Scan(&opt.ID, &opt.Position, &opt.Label, &opt.VoteCount, &opt.VotedByMe); err != nil {
			return err
		}
		p.Options = append(p.Options, opt)
		p.TotalVotes += opt.VoteCount
		return nil
	}, `SELECT o.id, o.position, o.label,
			COUNT(v.user_id)::int,
			COALESCE(BOOL_OR(v.user_id = $2), false)
		FROM space_poll_options o
		LEFT JOIN space_poll_votes v ON v.option_id = o.id
		WHERE o.poll_id = $1
		GROUP BY o.id, o.position, o.label
		ORDER BY o.position ASC`, pollID, userID); err != nil {
		return nil, "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_id)::int FROM space_poll_votes WHERE poll_id=$1`, pollID).Scan(&p.VoterCount); err != nil {
		return nil, "", err
	}
	return &p, threadRootID.String, nil
}

func neutralPollCopy(p *SpacePoll) SpacePoll {
	cp := *p
	cp.Options = make([]SpacePollOption, len(p.Options))
	for i, opt := range p.Options {
		opt.VotedByMe = false
		cp.Options[i] = opt
	}
	return cp
}

func (db *Database) CreateSpacePoll(ctx context.Context, userID, spaceID, conversationID, threadRootID, question string, options []string, allowMultiple bool, endsAt *time.Time) (*SpaceMessage, error) {
	question = strings.TrimSpace(question)
	if n := utf8.RuneCountInString(question); n < 1 || n > MaxPollQuestionRunes {
		return nil, ErrSpaceInvalid
	}
	cleanOptions := make([]string, 0, len(options))
	for _, raw := range options {
		label := strings.TrimSpace(raw)
		if label == "" {
			continue
		}
		if utf8.RuneCountInString(label) > MaxPollOptionRunes {
			return nil, ErrSpaceInvalid
		}
		cleanOptions = append(cleanOptions, label)
	}
	if len(cleanOptions) < 2 || len(cleanOptions) > MaxPollOptions {
		return nil, ErrSpaceInvalid
	}
	now := time.Now().UTC()
	if endsAt != nil {
		end := endsAt.UTC()
		if !end.After(now.Add(30*time.Second)) || end.After(now.Add(MaxPollDuration+time.Minute)) {
			return nil, ErrSpaceInvalid
		}
		endsAt = &end
	}

	// Plain-text fallback line so phone clients display a clean line without needing new UI.
	fallbackText := "Poll: " + question
	content := []MessageSpan{{Type: "text", Text: fallbackText}}
	autoModContent := []MessageSpan{{Type: "text", Text: question + " " + strings.Join(cleanOptions, " ")}}

	msgID := "msg_" + uuid.NewString()
	pollID := "poll_" + uuid.NewString()
	var blockedHits []autoModHit
	var out *SpaceMessage

	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if conversationID != "" {
			audience, err := conversationAudienceTx(ctx, tx, conversationID)
			if err != nil {
				return err
			}
			if audience == ChannelAudienceDirect || audience == ChannelAudienceGroup {
				if err := unhideDirectTx(ctx, tx, conversationID); err != nil {
					return err
				}
			}
		}
		if threadRootID != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 AND thread_root_id IS NULL)`, threadRootID, spaceID, conversationID).Scan(&exists); err != nil || !exists {
				return ErrSpaceInvalid
			}
			if err := ensureThreadRecordTx(ctx, tx, userID, spaceID, conversationID, threadRootID); err != nil {
				return err
			}
		}
		autoModHits, err := evaluateAutoModMessageTx(ctx, tx, spaceID, conversationID, userID, autoModContent)
		if err != nil {
			return err
		}
		for _, hit := range autoModHits {
			if hit.rule.ActionBlock {
				blockedHits = autoModHits
				return ErrAutoModBlocked
			}
		}
		rawContent, _ := json.Marshal(content)
		var seq int64
		var createdAt time.Time
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO space_messages(id, space_id, conversation_id, sender_user_id, content, artifact_ids, thread_root_id, silent, reply_notify)
			 VALUES($1, $2, NULLIF($3,''), $4, $5, '{}'::text[], NULLIF($6,''), false, true)
			 RETURNING seq, created_at`,
			msgID, spaceID, conversationID, userID, rawContent, threadRootID,
		).Scan(&seq, &createdAt); err != nil {
			return err
		}
		if conversationID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET updated_at=NOW() WHERE id=$1`, conversationID); err != nil {
				return err
			}
			if threadRootID == "" {
				if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET last_message_at=NOW() WHERE id=$1`, conversationID); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_polls(id, space_id, conversation_id, message_id, question, allow_multiple, ends_at, created_by_user_id)
			 VALUES($1, $2, NULLIF($3,''), $4, $5, $6, $7, $8)`,
			pollID, spaceID, conversationID, msgID, question, allowMultiple, endsAt, userID,
		); err != nil {
			return err
		}
		for idx, label := range cleanOptions {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO space_poll_options(id, poll_id, space_id, position, label) VALUES($1, $2, $3, $4, $5)`,
				"popt_"+uuid.NewString(), pollID, spaceID, idx, label,
			); err != nil {
				return err
			}
		}
		msg := &SpaceMessage{}
		if err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id WHERE m.id=$1`, msgID), msg); err != nil {
			return err
		}
		if err := loadSpaceMessageReferencesTx(ctx, tx, msg, userID); err != nil {
			return err
		}
		if err := applyAutoModConsequencesTx(ctx, tx, spaceID, conversationID, userID, autoModHits); err != nil {
			return err
		}
		out = msg
		if threadRootID != "" {
			var payload map[string]any
			if rawMsg, err := json.Marshal(msg); err == nil {
				_ = json.Unmarshal(rawMsg, &payload)
			}
			return recordThreadAwareEventTx(ctx, tx, spaceID, userID, threadRootID, "message.created", msgID, payload)
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", msgID, msg)
		return err
	})
	if errors.Is(err, ErrAutoModBlocked) && len(blockedHits) > 0 {
		db.recordBlockedAutoModHits(ctx, spaceID, conversationID, userID, blockedHits)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) VoteSpacePoll(ctx context.Context, userID, spaceID, pollID string, optionIDs []string) (*SpacePoll, error) {
	optionIDs = uniqueSpaceIDs(optionIDs)
	var out *SpacePoll
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		poll, threadRootID, err := loadPollByIDTx(ctx, tx, spaceID, pollID, userID)
		if err != nil {
			return err
		}
		if err := requireSpaceChannelReactTx(ctx, tx, userID, spaceID, poll.ConversationID); err != nil {
			return err
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = poll.MessageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, poll.ConversationID, rootCheck); err != nil {
			return err
		}
		if poll.Closed {
			return ErrSpaceInvalid
		}
		if !poll.AllowMultiple && len(optionIDs) > 1 {
			return ErrSpaceInvalid
		}
		validOpts := make(map[string]bool, len(poll.Options))
		for _, opt := range poll.Options {
			validOpts[opt.ID] = true
		}
		for _, id := range optionIDs {
			if !validOpts[id] {
				return ErrSpaceInvalid
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_poll_votes WHERE poll_id=$1 AND user_id=$2`, pollID, userID); err != nil {
			return err
		}
		for _, optID := range optionIDs {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO space_poll_votes(poll_id, option_id, space_id, user_id) VALUES($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
				pollID, optID, spaceID, userID,
			); err != nil {
				return err
			}
		}
		updated, _, err := loadPollByIDTx(ctx, tx, spaceID, pollID, userID)
		if err != nil {
			return err
		}
		out = updated
		payload := map[string]any{
			"conversation_id":  updated.ConversationID,
			"message_id":       updated.MessageID,
			"poll":             neutralPollCopy(updated),
			"actor_option_ids": optionIDs,
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.poll_updated", updated.MessageID, payload)
	})
	return out, err
}

func canManagePollTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, creatorID string) error {
	if creatorID != "" && creatorID == userID {
		return requireSpaceChannelReadTx(ctx, tx, userID, spaceID, conversationID)
	}
	if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionPollsManage); err == nil {
		return nil
	}
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesManage)
}

func (db *Database) CloseSpacePoll(ctx context.Context, userID, spaceID, pollID string) (*SpacePoll, error) {
	var out *SpacePoll
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		poll, threadRootID, err := loadPollByIDTx(ctx, tx, spaceID, pollID, userID)
		if err != nil {
			return err
		}
		if err := canManagePollTx(ctx, tx, userID, spaceID, poll.ConversationID, poll.CreatedByUserID); err != nil {
			return err
		}
		if poll.ClosedAt == nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_polls SET closed_at=NOW() WHERE id=$1`, pollID); err != nil {
				return err
			}
		}
		updated, _, err := loadPollByIDTx(ctx, tx, spaceID, pollID, userID)
		if err != nil {
			return err
		}
		out = updated
		payload := map[string]any{
			"conversation_id": updated.ConversationID,
			"message_id":      updated.MessageID,
			"poll":            neutralPollCopy(updated),
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = updated.MessageID
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.poll_updated", updated.MessageID, payload)
	})
	return out, err
}

func (db *Database) DeleteSpacePoll(ctx context.Context, userID, spaceID, pollID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		poll, threadRootID, err := loadPollByIDTx(ctx, tx, spaceID, pollID, userID)
		if err != nil {
			return err
		}
		if err := canManagePollTx(ctx, tx, userID, spaceID, poll.ConversationID, poll.CreatedByUserID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_messages WHERE id=$1 AND space_id=$2`, poll.MessageID, spaceID); err != nil {
			return err
		}
		if poll.CreatedByUserID != "" && poll.CreatedByUserID != userID {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "poll.deleted", poll.ID, map[string]any{
				"conversation_id": poll.ConversationID,
			}); err != nil {
				return err
			}
		}
		payload := map[string]any{
			"conversation_id": poll.ConversationID,
			"message_id":      poll.MessageID,
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = poll.MessageID
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.deleted", poll.MessageID, payload)
	})
}
