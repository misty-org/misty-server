package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

func BotOwnsUntouchedWorkSession(ev *CalendarEvent, botID string) bool {
	return ev != nil && ev.Kind == "work_session" && ev.CreatedByKind == "bot" &&
		botID != "" && ev.CreatedByBotID == botID && ev.OwnerTouchedAt == nil
}

func (db *Database) CreateCalendarEvent(ctx context.Context, userID string, in CreateCalendarEventInput) (*CalendarEventWriteResult, error) {
	title := strings.TrimSpace(in.Title)
	if !validCalendarKinds[in.Kind] || title == "" || len(title) > 256 || in.EstimatedMinutes < 0 || in.EstimatedMinutes > 10080 {
		return nil, ErrOwnerSyncInvalid
	}
	if in.StartAt != nil && in.EndAt != nil && !in.EndAt.After(*in.StartAt) {
		return nil, ErrOwnerSyncInvalid
	}
	location, reminderMinutes := strings.TrimSpace(in.Location), remindAsSet
	if in.ReminderMinutes != nil {
		reminderMinutes = *in.ReminderMinutes
	}
	if !validCalendarDetails(location, in.Color, reminderMinutes) {
		return nil, ErrOwnerSyncInvalid
	}
	rec, okR := normalizeJSONObject(in.RecurrenceJSON)
	if !okR {
		return nil, ErrOwnerSyncInvalid
	}
	actorKind := strings.TrimSpace(in.ActorKind)
	if actorKind == "" {
		actorKind = "owner"
	}
	if actorKind != "owner" && actorKind != "bot" {
		return nil, ErrOwnerSyncInvalid
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "cal_" + uuid.NewString()
	}
	var res *CalendarEventWriteResult
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var ownerTouched any
		lastChangedBy := "owner"
		createdBot := ""
		if actorKind == "owner" {
			ownerTouched = time.Now().UTC()
		} else {
			createdBot = strings.TrimSpace(in.ActorBotID)
			lastChangedBy = "bot:" + createdBot
		}
		ev, err := scanCalendarEvent(tx.QueryRowContext(ctx, `
			INSERT INTO owner_calendar_events (
				id, owner_user_id, kind, title, start_at, end_at, due_at, all_day, recurrence_json,
				link, source_site, source_id, linked_due_id, linked_task_id, attached_page_id,
				estimated_minutes, note, moved_note, unscheduled_reason,
				created_by_kind, created_by_bot_id, owner_touched_at, last_changed_by,
				location, color, reminder_minutes
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb,
				$10, $11, $12, $13, $14, $15,
				$16, $17, $18, $19,
				$20, $21, $22, $23,
				$24, $25, $26
			) RETURNING `+calendarEventColumns,
			id, userID, in.Kind, title, in.StartAt, in.EndAt, in.DueAt, in.AllDay, string(rec),
			strings.TrimSpace(in.Link), strings.TrimSpace(in.SourceSite), strings.TrimSpace(in.SourceID),
			strings.TrimSpace(in.LinkedDueID), strings.TrimSpace(in.LinkedTaskID), strings.TrimSpace(in.AttachedPageID),
			in.EstimatedMinutes, strings.TrimSpace(in.Note), strings.TrimSpace(in.MovedNote),
			strings.TrimSpace(in.UnscheduledReason), actorKind, createdBot, ownerTouched, lastChangedBy,
			location, in.Color, reminderMinutes))
		if err != nil {
			return err
		}
		changeID := ""
		if actorKind == "bot" {
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", createdBot, in.JobID, "created "+ev.Kind, "applied", []CalendarEvent{}, []CalendarEvent{*ev})
			if err != nil {
				return err
			}
			changeID = change.ID
		}
		res = &CalendarEventWriteResult{Event: ev, Applied: true, ChangeID: changeID}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: ev.ID})
	})
	return res, err
}

func (db *Database) UpdateCalendarEvent(ctx context.Context, userID, eventID string, in UpdateCalendarEventInput) (*CalendarEventWriteResult, error) {
	eventID = strings.TrimSpace(eventID)
	actorKind := strings.TrimSpace(in.ActorKind)
	if actorKind == "" {
		actorKind = "owner"
	}
	if eventID == "" || (actorKind != "owner" && actorKind != "bot") || in.ExpectedRevision < 0 {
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
		if in.ExpectedRevision > 0 && cur.Revision != in.ExpectedRevision {
			res = &CalendarEventWriteResult{Event: cur}
			return ErrOwnerSyncConflict
		}
		proposed, err := applyCalendarEventPatch(*cur, in)
		if err != nil {
			return err
		}
		// Server-enforced ownership: Bots may only edit untouched Bot-created work_sessions they own.
		if actorKind == "bot" && !BotOwnsUntouchedWorkSession(cur, strings.TrimSpace(in.ActorBotID)) {
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", strings.TrimSpace(in.ActorBotID),
				in.JobID, "suggested edit to "+cur.Title, "suggested", []CalendarEvent{*cur}, []CalendarEvent{proposed})
			if err != nil {
				return err
			}
			res = &CalendarEventWriteResult{Event: cur, Applied: false, SuggestedChange: change, ChangeID: change.ID}
			return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: change.ID})
		}
		var touchedArg any = cur.OwnerTouchedAt
		lastChangedBy := "bot:" + strings.TrimSpace(in.ActorBotID)
		if actorKind == "owner" {
			now := time.Now().UTC()
			touchedArg = &now
			lastChangedBy = "owner"
		}
		resetReminder := (cur.StartAt == nil) != (proposed.StartAt == nil) ||
			(cur.StartAt != nil && proposed.StartAt != nil && !cur.StartAt.Equal(*proposed.StartAt)) ||
			cur.ReminderMinutes != proposed.ReminderMinutes
		remArg := any(cur.ReminderSentAt)
		if resetReminder {
			remArg = nil
		}
		updated, err := scanCalendarEvent(tx.QueryRowContext(ctx, `
			UPDATE owner_calendar_events
			SET title = $3, start_at = $4, end_at = $5, due_at = $6, all_day = $7,
				recurrence_json = $8::jsonb, link = $9, linked_due_id = $10, linked_task_id = $11,
				attached_page_id = $12, estimated_minutes = $13, done_at = $14, note = $15,
				moved_note = $16, unscheduled_reason = $17,
				owner_touched_at = $18, last_changed_by = $19, reminder_sent_at = $20,
				location = $22, color = $23, reminder_minutes = $24,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND revision = $21
			RETURNING `+calendarEventColumns,
			eventID, userID, proposed.Title, proposed.StartAt, proposed.EndAt, proposed.DueAt, proposed.AllDay,
			string(proposed.RecurrenceJSON), proposed.Link, proposed.LinkedDueID, proposed.LinkedTaskID,
			proposed.AttachedPageID, proposed.EstimatedMinutes, proposed.DoneAt, proposed.Note,
			proposed.MovedNote, proposed.UnscheduledReason,
			touchedArg, lastChangedBy, remArg, cur.Revision,
			proposed.Location, proposed.Color, proposed.ReminderMinutes))
		if err != nil {
			return err
		}
		changeID := ""
		if actorKind == "bot" {
			change, err := recordCalendarChangeTx(ctx, tx, userID, "bot", strings.TrimSpace(in.ActorBotID),
				in.JobID, "updated "+updated.Title, "applied", []CalendarEvent{*cur}, []CalendarEvent{*updated})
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

func applyCalendarEventPatch(cur CalendarEvent, in UpdateCalendarEventInput) (CalendarEvent, error) {
	next := cur
	if in.Title != nil {
		next.Title = strings.TrimSpace(*in.Title)
	}
	if next.Title == "" || len(next.Title) > 256 {
		return CalendarEvent{}, ErrOwnerSyncInvalid
	}
	if in.StartAt != nil {
		t := in.StartAt.UTC()
		next.StartAt = &t
	}
	if in.EndAt != nil {
		t := in.EndAt.UTC()
		next.EndAt = &t
	}
	if next.StartAt != nil && next.EndAt != nil && !next.EndAt.After(*next.StartAt) {
		return CalendarEvent{}, ErrOwnerSyncInvalid
	}
	if in.DueAt != nil {
		t := in.DueAt.UTC()
		next.DueAt = &t
	}
	if in.AllDay != nil {
		next.AllDay = *in.AllDay
	}
	if len(bytes.TrimSpace(in.RecurrenceJSON)) > 0 {
		rec, ok := normalizeJSONObject(in.RecurrenceJSON)
		if !ok {
			return CalendarEvent{}, ErrOwnerSyncInvalid
		}
		next.RecurrenceJSON = json.RawMessage(rec)
	}
	if in.Link != nil {
		next.Link = strings.TrimSpace(*in.Link)
	}
	if in.LinkedDueID != nil {
		next.LinkedDueID = strings.TrimSpace(*in.LinkedDueID)
	}
	if in.LinkedTaskID != nil {
		next.LinkedTaskID = strings.TrimSpace(*in.LinkedTaskID)
	}
	if in.AttachedPageID != nil {
		next.AttachedPageID = strings.TrimSpace(*in.AttachedPageID)
	}
	if in.EstimatedMinutes != nil {
		if *in.EstimatedMinutes < 0 || *in.EstimatedMinutes > 10080 {
			return CalendarEvent{}, ErrOwnerSyncInvalid
		}
		next.EstimatedMinutes = *in.EstimatedMinutes
	}
	if in.Location != nil {
		next.Location = strings.TrimSpace(*in.Location)
	}
	if in.Color != nil {
		next.Color = *in.Color
	}
	if in.ReminderMinutes != nil {
		next.ReminderMinutes = *in.ReminderMinutes
	}
	if !validCalendarDetails(next.Location, next.Color, next.ReminderMinutes) {
		return CalendarEvent{}, ErrOwnerSyncInvalid
	}
	if in.Done != nil {
		if *in.Done {
			now := time.Now().UTC()
			next.DoneAt = &now
		} else {
			next.DoneAt = nil
		}
	}
	if in.Note != nil {
		next.Note = strings.TrimSpace(*in.Note)
	}
	if in.MovedNote != nil {
		next.MovedNote = strings.TrimSpace(*in.MovedNote)
	}
	if in.UnscheduledReason != nil {
		next.UnscheduledReason = strings.TrimSpace(*in.UnscheduledReason)
	}
	return next, nil
}
