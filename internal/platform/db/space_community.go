package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceCalendarEvent struct {
	ID              string     `json:"id"`
	SpaceID         string     `json:"space_id"`
	ConversationID  string     `json:"conversation_id,omitempty"`
	MessageID       string     `json:"message_id,omitempty"`
	Title           string     `json:"title"`
	Description     string     `json:"description,omitempty"`
	Location        string     `json:"location,omitempty"`
	StartsAt        time.Time  `json:"starts_at"`
	EndsAt          *time.Time `json:"ends_at,omitempty"`
	CreatedByUserID string     `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	GoingCount      int        `json:"going_count"`
	MaybeCount      int        `json:"maybe_count"`
	DeclinedCount   int        `json:"declined_count"`
	MyStatus        string     `json:"my_status,omitempty"`
}

type SpaceAnalyticsDaily struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

type SpaceAnalyticsChannel struct {
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
	MessageCount   int    `json:"message_count"`
	UniqueSenders  int    `json:"unique_senders"`
}

type SpaceAnalytics struct {
	MemberCount     int                     `json:"member_count"`
	ActiveSenders7d int                     `json:"active_senders_7d"`
	ActiveSenders30 int                     `json:"active_senders_30d"`
	Messages7d      int                     `json:"messages_7d"`
	Messages30d     int                     `json:"messages_30d"`
	DailyMessages   []SpaceAnalyticsDaily   `json:"daily_messages"`
	BusyChannels    []SpaceAnalyticsChannel `json:"busy_channels"`
}

func ownerCalendarSyncID(eventID, userID string) string {
	sum := sha256.Sum256([]byte(eventID + ":" + userID))
	return "scev_" + hex.EncodeToString(sum[:12])
}

func syncEventToOwnerCalendarTx(ctx context.Context, tx *sql.Tx, userID string, event *SpaceCalendarEvent, going bool) error {
	calID := ownerCalendarSyncID(event.ID, userID)
	if !going {
		_, err := tx.ExecContext(ctx,
			`UPDATE owner_calendar_events SET trashed_at=NOW(), updated_at=NOW(), revision=revision+1
			 WHERE id=$1 AND owner_user_id=$2 AND trashed_at IS NULL`,
			calID, userID,
		)
		return err
	}
	endAt := event.StartsAt.Add(time.Hour)
	if event.EndsAt != nil && event.EndsAt.After(event.StartsAt) {
		endAt = *event.EndsAt
	}
	title := event.Title
	if utf8.RuneCountInString(title) > 250 {
		title = string([]rune(title)[:250])
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO owner_calendar_events
			(id, owner_user_id, kind, title, start_at, end_at, all_day, link, source_site, source_id, note, created_by_kind, last_changed_by, trashed_at)
		 VALUES ($1, $2, 'event', $3, $4, $5, false, $6, 'misty_space_event', $7, $8, 'owner', 'space_event', NULL)
		 ON CONFLICT (id) DO UPDATE
		 SET title=EXCLUDED.title,
		     start_at=EXCLUDED.start_at,
		     end_at=EXCLUDED.end_at,
		     link=EXCLUDED.link,
		     note=EXCLUDED.note,
		     trashed_at=NULL,
		     updated_at=NOW(),
		     revision=owner_calendar_events.revision+1`,
		calID, userID, title, event.StartsAt.UTC(), endAt.UTC(), event.Location, event.ID, event.Description,
	)
	return err
}

func loadCalendarEventsTx(ctx context.Context, tx *sql.Tx, userID string, messages ...*SpaceMessage) error {
	if len(messages) == 0 {
		return nil
	}
	byMsg := make(map[string]*SpaceMessage, len(messages))
	msgIDs := make([]string, 0, len(messages))
	for _, m := range messages {
		byMsg[m.ID] = m
		msgIDs = append(msgIDs, m.ID)
	}
	events := make(map[string]*SpaceCalendarEvent)
	eventIDs := []string{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var e SpaceCalendarEvent
		var convID, msgID, createdBy sql.NullString
		var endsAt sql.NullTime
		if err := rows.Scan(&e.ID, &e.SpaceID, &convID, &msgID, &e.Title, &e.Description, &e.Location, &e.StartsAt, &endsAt, &createdBy, &e.CreatedAt); err != nil {
			return err
		}
		e.ConversationID = convID.String
		e.MessageID = msgID.String
		e.CreatedByUserID = createdBy.String
		if endsAt.Valid {
			t := endsAt.Time.UTC()
			e.EndsAt = &t
		}
		events[e.ID] = &e
		eventIDs = append(eventIDs, e.ID)
		if m, ok := byMsg[e.MessageID]; ok {
			m.Event = &e
		}
		return nil
	}, `SELECT id, space_id, conversation_id, message_id, title, description, location, starts_at, ends_at, created_by_user_id, created_at
		FROM space_calendar_events WHERE message_id = ANY($1)`, pq.Array(msgIDs)); err != nil {
		return err
	}
	if len(eventIDs) == 0 {
		return nil
	}
	return populateEventRSVPCountsTx(ctx, tx, userID, events, eventIDs)
}

func populateEventRSVPCountsTx(ctx context.Context, tx *sql.Tx, userID string, events map[string]*SpaceCalendarEvent, eventIDs []string) error {
	return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var eventID, status string
		var count int
		var isMine bool
		if err := rows.Scan(&eventID, &status, &count, &isMine); err != nil {
			return err
		}
		ev, ok := events[eventID]
		if !ok {
			return nil
		}
		switch status {
		case "going":
			ev.GoingCount = count
		case "maybe":
			ev.MaybeCount = count
		case "declined":
			ev.DeclinedCount = count
		}
		if isMine {
			ev.MyStatus = status
		}
		return nil
	}, `SELECT event_id, status, COUNT(*)::int, COALESCE(BOOL_OR(user_id=$2), false)
		FROM space_calendar_event_rsvps
		WHERE event_id = ANY($1)
		GROUP BY event_id, status`, pq.Array(eventIDs), userID)
}

func loadCalendarEventByIDTx(ctx context.Context, tx *sql.Tx, spaceID, eventID, userID string) (*SpaceCalendarEvent, string, error) {
	var e SpaceCalendarEvent
	var convID, msgID, createdBy, threadRootID sql.NullString
	var endsAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT e.id, e.space_id, e.conversation_id, e.message_id, e.title, e.description, e.location,
		e.starts_at, e.ends_at, e.created_by_user_id, e.created_at, COALESCE(m.thread_root_id,'')
		FROM space_calendar_events e
		LEFT JOIN space_messages m ON m.id = e.message_id
		WHERE e.id=$1 AND e.space_id=$2`, eventID, spaceID).
		Scan(&e.ID, &e.SpaceID, &convID, &msgID, &e.Title, &e.Description, &e.Location, &e.StartsAt, &endsAt, &createdBy, &e.CreatedAt, &threadRootID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrSpaceNotFound
	}
	if err != nil {
		return nil, "", err
	}
	e.ConversationID = convID.String
	e.MessageID = msgID.String
	e.CreatedByUserID = createdBy.String
	if endsAt.Valid {
		t := endsAt.Time.UTC()
		e.EndsAt = &t
	}
	m := map[string]*SpaceCalendarEvent{e.ID: &e}
	if err := populateEventRSVPCountsTx(ctx, tx, userID, m, []string{e.ID}); err != nil {
		return nil, "", err
	}
	return &e, threadRootID.String, nil
}

func (db *Database) ListSpaceCalendarEvents(ctx context.Context, userID, spaceID string) ([]SpaceCalendarEvent, error) {
	out := []SpaceCalendarEvent{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		events := make(map[string]*SpaceCalendarEvent)
		order := []string{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var e SpaceCalendarEvent
			var convID, msgID, createdBy sql.NullString
			var endsAt sql.NullTime
			if err := rows.Scan(&e.ID, &e.SpaceID, &convID, &msgID, &e.Title, &e.Description, &e.Location, &e.StartsAt, &endsAt, &createdBy, &e.CreatedAt); err != nil {
				return err
			}
			e.ConversationID = convID.String
			e.MessageID = msgID.String
			e.CreatedByUserID = createdBy.String
			if endsAt.Valid {
				t := endsAt.Time.UTC()
				e.EndsAt = &t
			}
			events[e.ID] = &e
			order = append(order, e.ID)
			return nil
		}, `SELECT id, space_id, conversation_id, message_id, title, description, location, starts_at, ends_at, created_by_user_id, created_at
			FROM space_calendar_events
			WHERE space_id=$1 AND COALESCE(ends_at, starts_at + interval '1 hour') >= NOW() - interval '24 hours'
			ORDER BY starts_at ASC LIMIT 100`, spaceID); err != nil {
			return err
		}
		if len(order) == 0 {
			return nil
		}
		if err := populateEventRSVPCountsTx(ctx, tx, userID, events, order); err != nil {
			return err
		}
		channelIDs := []string{}
		for _, id := range order {
			ev := events[id]
			// Filter strictly by channel readability so private channel events never leak.
			if err := requireSpaceChannelReadTx(ctx, tx, userID, spaceID, ev.ConversationID); err != nil {
				continue
			}
			out = append(out, *ev)
			channelIDs = append(channelIDs, ev.ConversationID)
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "channel", channelIDs)
	})
	return out, err
}

func (db *Database) CreateSpaceCalendarEvent(ctx context.Context, userID, spaceID, conversationID, title, description, location string, startsAt time.Time, endsAt *time.Time) (*SpaceMessage, error) {
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)
	location = strings.TrimSpace(location)
	if n := utf8.RuneCountInString(title); n < 1 || n > 200 {
		return nil, ErrSpaceInvalid
	}
	if utf8.RuneCountInString(description) > 2000 || utf8.RuneCountInString(location) > 300 {
		return nil, ErrSpaceInvalid
	}
	startUTC := startsAt.UTC()
	if endsAt != nil {
		e := endsAt.UTC()
		if !e.After(startUTC) {
			return nil, ErrSpaceInvalid
		}
		endsAt = &e
	}
	fallbackText := "Event: " + title + " — " + startUTC.Format("Jan 2, 15:04 UTC")
	content := []MessageSpan{{Type: "text", Text: fallbackText}}
	msgID := "msg_" + uuid.NewString()
	eventID := "sevt_" + uuid.NewString()
	var out *SpaceMessage

	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		rawContent, _ := json.Marshal(content)
		var seq int64
		var createdAt time.Time
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO space_messages(id, space_id, conversation_id, sender_user_id, content, artifact_ids, silent, reply_notify)
			 VALUES($1, $2, NULLIF($3,''), $4, $5, '{}'::text[], false, true)
			 RETURNING seq, created_at`,
			msgID, spaceID, conversationID, userID, rawContent,
		).Scan(&seq, &createdAt); err != nil {
			return err
		}
		if conversationID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET updated_at=NOW(), last_message_at=NOW() WHERE id=$1`, conversationID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_calendar_events(id, space_id, conversation_id, message_id, title, description, location, starts_at, ends_at, created_by_user_id)
			 VALUES($1, $2, NULLIF($3,''), $4, $5, $6, $7, $8, $9, $10)`,
			eventID, spaceID, conversationID, msgID, title, description, location, startUTC, endsAt, userID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_calendar_event_rsvps(event_id, space_id, user_id, status) VALUES($1, $2, $3, 'going')`,
			eventID, spaceID, userID,
		); err != nil {
			return err
		}
		ev, _, err := loadCalendarEventByIDTx(ctx, tx, spaceID, eventID, userID)
		if err != nil {
			return err
		}
		if err := syncEventToOwnerCalendarTx(ctx, tx, userID, ev, true); err != nil {
			return err
		}
		msg := &SpaceMessage{}
		if err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id WHERE m.id=$1`, msgID), msg); err != nil {
			return err
		}
		if err := loadSpaceMessageReferencesTx(ctx, tx, msg, userID); err != nil {
			return err
		}
		out = msg
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", msgID, msg)
		return err
	})
	return out, err
}

func (db *Database) SetSpaceCalendarEventRSVP(ctx context.Context, userID, spaceID, eventID, status string) (*SpaceCalendarEvent, error) {
	status = strings.TrimSpace(strings.ToLower(status))
	if status != "going" && status != "maybe" && status != "declined" {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceCalendarEvent
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		ev, threadRootID, err := loadCalendarEventByIDTx(ctx, tx, spaceID, eventID, userID)
		if err != nil {
			return err
		}
		if err := requireSpaceChannelReactTx(ctx, tx, userID, spaceID, ev.ConversationID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO space_calendar_event_rsvps(event_id, space_id, user_id, status, updated_at)
			 VALUES($1, $2, $3, $4, NOW())
			 ON CONFLICT (event_id, user_id) DO UPDATE SET status=EXCLUDED.status, updated_at=NOW()`,
			eventID, spaceID, userID, status,
		); err != nil {
			return err
		}
		updated, _, err := loadCalendarEventByIDTx(ctx, tx, spaceID, eventID, userID)
		if err != nil {
			return err
		}
		if err := syncEventToOwnerCalendarTx(ctx, tx, userID, updated, status == "going"); err != nil {
			return err
		}
		out = updated
		neutral := *updated
		neutral.MyStatus = ""
		payload := map[string]any{
			"conversation_id": updated.ConversationID,
			"message_id":      updated.MessageID,
			"event":           neutral,
			"actor_status":    status,
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = updated.MessageID
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.event_updated", updated.MessageID, payload)
	})
	return out, err
}

func (db *Database) DeleteSpaceCalendarEvent(ctx context.Context, userID, spaceID, eventID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		ev, threadRootID, err := loadCalendarEventByIDTx(ctx, tx, spaceID, eventID, userID)
		if err != nil {
			return err
		}
		if ev.CreatedByUserID != userID {
			if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, ev.ConversationID, PermissionMessagesManage); err != nil {
				return err
			}
		} else {
			if err := requireSpaceChannelReadTx(ctx, tx, userID, spaceID, ev.ConversationID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE owner_calendar_events SET trashed_at=NOW(), updated_at=NOW(), revision=revision+1
			 WHERE source_site='misty_space_event' AND source_id=$1 AND trashed_at IS NULL`,
			eventID,
		); err != nil {
			return err
		}
		if ev.MessageID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_messages WHERE id=$1 AND space_id=$2`, ev.MessageID, spaceID); err != nil {
				return err
			}
			payload := map[string]any{
				"conversation_id": ev.ConversationID,
				"message_id":      ev.MessageID,
			}
			if threadRootID != "" {
				payload["thread_root_id"] = threadRootID
			}
			rootCheck := threadRootID
			if rootCheck == "" {
				rootCheck = ev.MessageID
			}
			return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.deleted", ev.MessageID, payload)
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM space_calendar_events WHERE id=$1 AND space_id=$2`, eventID, spaceID)
		return err
	})
}
