package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type CalendarChange struct {
	ID          string          `json:"id"`
	OwnerUserID string          `json:"owner_user_id"`
	ActorKind   string          `json:"actor_kind"`
	ActorBotID  string          `json:"actor_bot_id,omitempty"`
	JobID       string          `json:"job_id,omitempty"`
	Note        string          `json:"note,omitempty"`
	BeforeJSON  json.RawMessage `json:"before_json"`
	AfterJSON   json.RawMessage `json:"after_json"`
	State       string          `json:"state"`
	CreatedAt   time.Time       `json:"created_at"`
	ResolvedAt  *time.Time      `json:"resolved_at,omitempty"`
}

type SkippedUndoItem struct {
	EventID string `json:"event_id"`
	Title   string `json:"title"`
	Reason  string `json:"reason"`
}

type UndoCalendarChangeResult struct {
	Change   CalendarChange    `json:"change"`
	Reverted []string          `json:"reverted"`
	Skipped  []SkippedUndoItem `json:"skipped"`
}

const calendarChangeColumns = `id, owner_user_id, actor_kind, actor_bot_id, run_id, note,
	before, data, state, created_at, resolved_at`

func scanCalendarChange(scanner interface{ Scan(...any) error }) (*CalendarChange, error) {
	var (
		c          CalendarChange
		before     []byte
		after      []byte
		resolvedAt sql.NullTime
	)
	if err := scanner.Scan(&c.ID, &c.OwnerUserID, &c.ActorKind, &c.ActorBotID, &c.JobID,
		&c.Note, &before, &after, &c.State, &c.CreatedAt, &resolvedAt); err != nil {
		return nil, err
	}
	c.BeforeJSON = json.RawMessage(before)
	c.AfterJSON = json.RawMessage(after)
	if resolvedAt.Valid {
		t := resolvedAt.Time
		c.ResolvedAt = &t
	}
	return &c, nil
}

func recordCalendarChangeTx(ctx context.Context, tx *sql.Tx, userID, actorKind, actorBotID, jobID, note, state string,
	before, after []CalendarEvent) (*CalendarChange, error) {
	beforeRaw, err := json.Marshal(before)
	if err != nil {
		return nil, err
	}
	afterRaw, err := json.Marshal(after)
	if err != nil {
		return nil, err
	}
	id := "cchg_" + uuid.NewString()
	return scanCalendarChange(tx.QueryRowContext(ctx, `
		INSERT INTO history (about, kind, id, owner_user_id, actor_kind, actor_bot_id, run_id, note, before, data, state)
		VALUES ('calendar', 'changed', $1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9)
		RETURNING `+calendarChangeColumns,
		id, userID, actorKind, actorBotID, jobID, note, string(beforeRaw), string(afterRaw), state))
}

func (db *Database) TrashCalendarEvent(ctx context.Context, userID, eventID, actorKind, actorBotID, jobID string, expectedRevision int64) (*CalendarEventWriteResult, error) {
	eventID = strings.TrimSpace(eventID)
	if actorKind == "" {
		actorKind = "owner"
	}
	if eventID == "" || (actorKind != "owner" && actorKind != "bot") || expectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var res *CalendarEventWriteResult
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanCalendarEvent(tx.QueryRowContext(ctx, `SELECT `+calendarEventColumns+`
			FROM owner_calendar_events WHERE id = $1 AND owner_user_id = $2 AND trashed_at IS NULL FOR UPDATE`,
			eventID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if expectedRevision > 0 && cur.Revision != expectedRevision {
			res = &CalendarEventWriteResult{Event: cur}
			return ErrOwnerSyncConflict
		}
		if actorKind == "bot" && !BotOwnsUntouchedWorkSession(cur, strings.TrimSpace(actorBotID)) {
			proposed := *cur
			now := time.Now().UTC()
			proposed.TrashedAt = &now
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", strings.TrimSpace(actorBotID),
				jobID, "suggested removing "+cur.Title, "suggested", []CalendarEvent{*cur}, []CalendarEvent{proposed})
			if err != nil {
				return err
			}
			res = &CalendarEventWriteResult{Event: cur, Applied: false, SuggestedChange: change, ChangeID: change.ID}
			return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: change.ID})
		}
		var touchedArg any = cur.OwnerTouchedAt
		lastChangedBy := "bot:" + strings.TrimSpace(actorBotID)
		if actorKind == "owner" {
			now := time.Now().UTC()
			touchedArg = &now
			lastChangedBy = "owner"
		}
		updated, err := scanCalendarEvent(tx.QueryRowContext(ctx, `
			UPDATE owner_calendar_events
			SET trashed_at = now(), owner_touched_at = $3, last_changed_by = $4,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND revision = $5
			RETURNING `+calendarEventColumns, eventID, userID, touchedArg, lastChangedBy, cur.Revision))
		if err != nil {
			return err
		}
		changeID := ""
		if actorKind == "bot" {
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", strings.TrimSpace(actorBotID),
				jobID, "removed "+cur.Title, "applied", []CalendarEvent{*cur}, []CalendarEvent{*updated})
			if err != nil {
				return err
			}
			changeID = change.ID
		}
		res = &CalendarEventWriteResult{Event: updated, Applied: true, ChangeID: changeID}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: eventID})
	})
	return res, err
}

func (db *Database) RestoreCalendarEvent(ctx context.Context, userID, eventID, actorKind, actorBotID, jobID string) (*CalendarEventWriteResult, error) {
	eventID = strings.TrimSpace(eventID)
	if actorKind == "" {
		actorKind = "owner"
	}
	if eventID == "" || (actorKind != "owner" && actorKind != "bot") {
		return nil, ErrOwnerSyncInvalid
	}
	var res *CalendarEventWriteResult
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanCalendarEvent(tx.QueryRowContext(ctx, `SELECT `+calendarEventColumns+`
			FROM owner_calendar_events WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`,
			eventID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if actorKind == "bot" && !BotOwnsUntouchedWorkSession(cur, strings.TrimSpace(actorBotID)) {
			return ErrOwnerSyncForbidden
		}
		var touchedArg any = cur.OwnerTouchedAt
		lastChangedBy := "bot:" + strings.TrimSpace(actorBotID)
		if actorKind == "owner" {
			now := time.Now().UTC()
			touchedArg = &now
			lastChangedBy = "owner"
		}
		updated, err := scanCalendarEvent(tx.QueryRowContext(ctx, `
			UPDATE owner_calendar_events
			SET trashed_at = NULL, owner_touched_at = $3, last_changed_by = $4,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+calendarEventColumns, eventID, userID, touchedArg, lastChangedBy))
		if err != nil {
			return err
		}
		changeID := ""
		if actorKind == "bot" {
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", strings.TrimSpace(actorBotID),
				jobID, "restored "+updated.Title, "applied", []CalendarEvent{*cur}, []CalendarEvent{*updated})
			if err != nil {
				return err
			}
			changeID = change.ID
		}
		res = &CalendarEventWriteResult{Event: updated, Applied: true, ChangeID: changeID}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: eventID})
	})
	return res, err
}

func (db *Database) ListCalendarChanges(ctx context.Context, userID, state string, limit int) ([]CalendarChange, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []CalendarChange{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+calendarChangeColumns+`
			FROM history
			WHERE about = 'calendar' AND owner_user_id = $1 AND ($2 = '' OR state = $2)
			ORDER BY created_at DESC, id DESC LIMIT $3`, userID, strings.TrimSpace(state), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCalendarChange(rows)
			if err != nil {
				return err
			}
			out = append(out, *c)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) AcceptCalendarSuggestion(ctx context.Context, userID, changeID string) (*CalendarChange, error) {
	changeID = strings.TrimSpace(changeID)
	if changeID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *CalendarChange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanCalendarChange(tx.QueryRowContext(ctx, `SELECT `+calendarChangeColumns+`
			FROM history WHERE about = 'calendar' AND id = $1 AND owner_user_id = $2 FOR UPDATE`, changeID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if cur.State != "suggested" {
			return ErrOwnerSyncConflict
		}
		var proposed []CalendarEvent
		if err := json.Unmarshal(cur.AfterJSON, &proposed); err != nil {
			return err
		}
		for _, item := range proposed {
			if _, err := tx.ExecContext(ctx, `
				UPDATE owner_calendar_events
				SET title = $3, start_at = $4, end_at = $5, due_at = $6, all_day = $7,
					note = $8, moved_note = $9, unscheduled_reason = $10, trashed_at = $11,
					owner_touched_at = now(), last_changed_by = 'owner',
					location = $12, color = $13, reminder_minutes = $14,
					reminder_sent_at = NULL, revision = revision + 1, updated_at = now()
				WHERE id = $1 AND owner_user_id = $2
			`, item.ID, userID, item.Title, item.StartAt, item.EndAt, item.DueAt, item.AllDay,
				item.Note, item.MovedNote, item.UnscheduledReason, item.TrashedAt,
				item.Location, item.Color, item.ReminderMinutes); err != nil {
				return err
			}
		}
		updated, err := scanCalendarChange(tx.QueryRowContext(ctx, `
			UPDATE history SET state = 'accepted', resolved_at = now()
			WHERE about = 'calendar' AND id = $1 AND owner_user_id = $2 RETURNING `+calendarChangeColumns, changeID, userID))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: changeID})
	})
	return out, err
}

func (db *Database) DeclineCalendarSuggestion(ctx context.Context, userID, changeID string) (*CalendarChange, error) {
	changeID = strings.TrimSpace(changeID)
	if changeID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *CalendarChange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		updated, err := scanCalendarChange(tx.QueryRowContext(ctx, `
			UPDATE history SET state = 'declined', resolved_at = now()
			WHERE about = 'calendar' AND id = $1 AND owner_user_id = $2 AND state = 'suggested'
			RETURNING `+calendarChangeColumns, changeID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: changeID})
	})
	return out, err
}

func (db *Database) UndoCalendarChange(ctx context.Context, userID, changeID string) (*UndoCalendarChangeResult, error) {
	changeID = strings.TrimSpace(changeID)
	if changeID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	out := &UndoCalendarChangeResult{Reverted: []string{}, Skipped: []SkippedUndoItem{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanCalendarChange(tx.QueryRowContext(ctx, `SELECT `+calendarChangeColumns+`
			FROM history WHERE about = 'calendar' AND id = $1 AND owner_user_id = $2 FOR UPDATE`, changeID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if cur.State != "applied" && cur.State != "accepted" {
			return ErrOwnerSyncConflict
		}
		// An agent takes back only what it did itself.
		if access := runAccessFrom(ctx); access != nil && (cur.ActorKind != "bot" || cur.ActorBotID != access.run.BotID) {
			return ErrOwnerSyncForbidden
		}
		var beforeList, afterList []CalendarEvent
		if err := json.Unmarshal(cur.BeforeJSON, &beforeList); err != nil {
			return err
		}
		if err := json.Unmarshal(cur.AfterJSON, &afterList); err != nil {
			return err
		}
		beforeByID := map[string]CalendarEvent{}
		for _, b := range beforeList {
			beforeByID[b.ID] = b
		}
		for _, afterEv := range afterList {
			// Never revert scraped due dates or scraped events.
			if afterEv.SourceSite != "" && (afterEv.Kind == "due_item" || afterEv.Kind == "event") {
				out.Skipped = append(out.Skipped, SkippedUndoItem{
					EventID: afterEv.ID, Title: afterEv.Title, Reason: "scraped_source_preserved",
				})
				continue
			}
			live, err := scanCalendarEvent(tx.QueryRowContext(ctx, `SELECT `+calendarEventColumns+`
				FROM owner_calendar_events WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, afterEv.ID, userID))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if live.OwnerTouchedAt != nil && live.OwnerTouchedAt.After(cur.CreatedAt) {
				out.Skipped = append(out.Skipped, SkippedUndoItem{
					EventID: live.ID, Title: live.Title, Reason: "modified_by_owner_later",
				})
				continue
			}
			prev, existed := beforeByID[afterEv.ID]
			if !existed {
				if _, err := tx.ExecContext(ctx, `UPDATE owner_calendar_events
					SET trashed_at = now(), last_changed_by = 'owner_undo', revision = revision + 1, updated_at = now()
					WHERE id = $1 AND owner_user_id = $2`, afterEv.ID, userID); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE owner_calendar_events
					SET title = $3, start_at = $4, end_at = $5, due_at = $6, note = $7, moved_note = $8,
						unscheduled_reason = $9, trashed_at = $10, last_changed_by = 'owner_undo',
						location = $11, color = $12, reminder_minutes = $13,
						reminder_sent_at = NULL, revision = revision + 1, updated_at = now()
					WHERE id = $1 AND owner_user_id = $2`,
					prev.ID, userID, prev.Title, prev.StartAt, prev.EndAt, prev.DueAt,
					prev.Note, prev.MovedNote, prev.UnscheduledReason, prev.TrashedAt,
					prev.Location, prev.Color, prev.ReminderMinutes); err != nil {
					return err
				}
			}
			out.Reverted = append(out.Reverted, afterEv.ID)
		}
		updated, err := scanCalendarChange(tx.QueryRowContext(ctx, `
			UPDATE history SET state = 'undone', resolved_at = now()
			WHERE about = 'calendar' AND id = $1 AND owner_user_id = $2 RETURNING `+calendarChangeColumns, changeID, userID))
		if err != nil {
			return err
		}
		out.Change = *updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: changeID})
	})
	return out, err
}
