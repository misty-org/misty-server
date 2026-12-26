package db

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// RescheduleMissedSessions runs the server-side fixed-rule rescheduler across all accounts with missed work_sessions.
func (db *Database) RescheduleMissedSessions(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	handled := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ownerRows, err := tx.QueryContext(ctx, `SELECT DISTINCT owner_user_id FROM owner_calendar_events
			WHERE kind = 'work_session' AND trashed_at IS NULL AND done_at IS NULL
			  AND end_at IS NOT NULL AND end_at < $1 AND unscheduled_reason = ''
			  AND recurrence_json = '{}'::jsonb`, now.UTC())
		if err != nil {
			return err
		}
		owners := []string{}
		for ownerRows.Next() {
			var uid string
			if err := ownerRows.Scan(&uid); err != nil {
				ownerRows.Close()
				return err
			}
			owners = append(owners, uid)
		}
		if err := cmp.Or(ownerRows.Err(), ownerRows.Close()); err != nil {
			return err
		}
		for _, uid := range owners {
			n, err := rescheduleOwnerMissedTx(ctx, tx, uid, now.UTC())
			if err != nil {
				return err
			}
			handled += n
		}
		return nil
	})
	return handled, err
}

func rescheduleOwnerMissedTx(ctx context.Context, tx *sql.Tx, userID string, now time.Time) (int, error) {
	settings, err := loadCalendarSettingsTx(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+calendarEventColumns+`
		FROM owner_calendar_events WHERE owner_user_id = $1 AND trashed_at IS NULL FOR UPDATE`, userID)
	if err != nil {
		return 0, err
	}
	dueByID := map[string]*time.Time{}
	busy := []TimeInterval{}
	missed := []CalendarEvent{}
	for rows.Next() {
		ev, err := scanCalendarEvent(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if ev.Kind == "due_item" && ev.DueAt != nil {
			t := ev.DueAt.UTC()
			dueByID[ev.ID] = &t
		}
		if ev.DoneAt == nil && ev.StartAt != nil && ev.EndAt != nil && ev.EndAt.After(now) {
			busy = append(busy, TimeInterval{Start: ev.StartAt.UTC(), End: ev.EndAt.UTC()})
		}
		// Moving a session that repeats would move all of its repeats.
		repeats := len(bytes.TrimSpace(ev.RecurrenceJSON)) > 2
		if ev.Kind == "work_session" && !repeats && ev.DoneAt == nil && ev.EndAt != nil && ev.EndAt.Before(now) && ev.UnscheduledReason == "" {
			missed = append(missed, *ev)
		}
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	handled := 0
	for _, ev := range missed {
		var deadline *time.Time
		if ev.LinkedDueID != "" {
			deadline = dueByID[ev.LinkedDueID]
		} else if ev.DueAt != nil {
			t := ev.DueAt.UTC()
			deadline = &t
		}
		dec := PlanMissedSessionReschedule(now, settings, ev, deadline, busy)
		switch dec.Action {
		case "move":
			updated, err := scanCalendarEvent(tx.QueryRowContext(ctx, `
				UPDATE owner_calendar_events
				SET start_at = $3, end_at = $4, moved_note = $5, unscheduled_reason = '',
					last_changed_by = 'server', reminder_sent_at = NULL, revision = revision + 1, updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 RETURNING `+calendarEventColumns,
				ev.ID, userID, dec.NewStart, dec.NewEnd, dec.MovedNote))
			if err != nil {
				return handled, err
			}
			if _, err := recordCalendarChangeTx(ctx, tx, userID, "server", "", "", dec.MovedNote, "applied", []CalendarEvent{ev}, []CalendarEvent{*updated}); err != nil {
				return handled, err
			}
			busy = append(busy, TimeInterval{Start: *dec.NewStart, End: *dec.NewEnd})
			handled++
		case "unscheduled":
			if _, err := tx.ExecContext(ctx, `
				UPDATE owner_calendar_events
				SET unscheduled_reason = $3, last_changed_by = 'server', revision = revision + 1, updated_at = now()
				WHERE id = $1 AND owner_user_id = $2`, ev.ID, userID, dec.UnscheduledReason); err != nil {
				return handled, err
			}
			handled++
		case "suggest", "suggest_unscheduled":
			var hasPending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM owner_calendar_changes
				WHERE owner_user_id = $1 AND state = 'suggested' AND before_json::text LIKE '%' || $2 || '%'
			)`, userID, ev.ID).Scan(&hasPending); err != nil {
				return handled, err
			}
			if hasPending {
				continue
			}
			proposed := ev
			if dec.NewStart != nil && dec.NewEnd != nil {
				proposed.StartAt, proposed.EndAt = dec.NewStart, dec.NewEnd
				proposed.MovedNote = dec.MovedNote
			} else {
				proposed.UnscheduledReason = dec.UnscheduledReason
			}
			if _, err := recordCalendarChangeTx(ctx, tx, userID, "server", "", "", dec.MovedNote, "suggested", []CalendarEvent{ev}, []CalendarEvent{proposed}); err != nil {
				return handled, err
			}
			handled++
		}
	}
	if handled > 0 {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: "rescheduled"}); err != nil {
			return handled, err
		}
	}
	return handled, nil
}

// CollectDueReminders atomically marks due calendar events/sessions as reminded and returns push payloads.
func (db *Database) CollectDueReminders(ctx context.Context, now time.Time) ([]CalendarReminder, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := []CalendarReminder{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			WITH due AS (
				SELECT e.id, COALESCE(s.timezone, 'UTC') AS timezone
				FROM owner_calendar_events e
				LEFT JOIN owner_calendar_settings s ON s.owner_user_id = e.owner_user_id
				WHERE e.trashed_at IS NULL AND e.done_at IS NULL AND e.reminder_sent_at IS NULL
				  AND e.start_at IS NOT NULL AND e.start_at > $1
				  AND COALESCE(s.reminder_minutes_before, 15) > 0
				  AND e.start_at <= $1 + make_interval(mins => COALESCE(s.reminder_minutes_before, 15))
				FOR UPDATE OF e SKIP LOCKED
			)
			UPDATE owner_calendar_events e
			SET reminder_sent_at = $1
			FROM due
			WHERE e.id = due.id
			RETURNING e.id, e.owner_user_id, e.kind, e.title, e.start_at, e.recurrence_json, due.timezone
		`, now.UTC())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r CalendarReminder
			var recurrence []byte
			var timezone string
			if err := rows.Scan(&r.EventID, &r.OwnerUserID, &r.Kind, &r.Title, &r.StartAt, &recurrence, &timezone); err != nil {
				return err
			}
			// Its first repeat was removed or moved, so nothing happens at this time.
			var rule calendarRepeat
			if json.Unmarshal(recurrence, &rule) == nil && rule.skips(r.StartAt, calendarLocation(timezone)) {
				continue
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// CollectLateAutomations marks late enabled automations as notified and returns notice payloads.
func (db *Database) CollectLateAutomations(ctx context.Context, now time.Time) ([]LateAutomationNotice, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := []LateAutomationNotice{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			UPDATE owner_bot_automations
			SET late_notified_at = $1, updated_at = now()
			WHERE enabled = true AND deleted_at IS NULL
			  AND late_after IS NOT NULL AND late_after <= $1 AND late_notified_at IS NULL
			RETURNING id, owner_user_id, bot_id, name, late_after
		`, now.UTC())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n LateAutomationNotice
			if err := rows.Scan(&n.AutomationID, &n.OwnerUserID, &n.BotID, &n.Name, &n.LateAfter); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, err
}
