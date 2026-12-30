package db

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	AccountTopicCalendar    = "calendar"
	maxCalendarExpandEvents = 200
	maxCalendarRepeatSteps  = 4000
)

var (
	hhmmPattern        = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	validCalendarKinds = map[string]bool{"event": true, "due_item": true, "work_session": true}
)

type UsableHoursWindow struct {
	Day   int    `json:"day"`   // 0=Sunday .. 6=Saturday
	Start string `json:"start"` // HH:MM
	End   string `json:"end"`   // HH:MM
}

type CalendarSettings struct {
	OwnerUserID           string              `json:"owner_user_id"`
	Timezone              string              `json:"timezone"`
	UsableHours           []UsableHoursWindow `json:"usable_hours"`
	MaxSessionMinutes     int                 `json:"max_session_minutes"`
	ReminderMinutesBefore int                 `json:"reminder_minutes_before"`
	UpdatedAt             time.Time           `json:"updated_at"`
}

type CalendarSettingsInput struct {
	Timezone              string              `json:"timezone"`
	UsableHours           []UsableHoursWindow `json:"usable_hours"`
	MaxSessionMinutes     int                 `json:"max_session_minutes"`
	ReminderMinutesBefore int                 `json:"reminder_minutes_before"`
}

type CalendarEvent struct {
	ID                string          `json:"id"`
	OwnerUserID       string          `json:"owner_user_id"`
	Kind              string          `json:"kind"`
	Title             string          `json:"title"`
	StartAt           *time.Time      `json:"start_at,omitempty"`
	EndAt             *time.Time      `json:"end_at,omitempty"`
	DueAt             *time.Time      `json:"due_at,omitempty"`
	AllDay            bool            `json:"all_day"`
	RecurrenceJSON    json.RawMessage `json:"recurrence_json"`
	Link              string          `json:"link,omitempty"`
	SourceSite        string          `json:"source_site,omitempty"`
	SourceID          string          `json:"source_id,omitempty"`
	LinkedDueID       string          `json:"linked_due_id,omitempty"`
	LinkedTaskID      string          `json:"linked_task_id,omitempty"`
	AttachedPageID    string          `json:"attached_page_id,omitempty"`
	EstimatedMinutes  int             `json:"estimated_minutes"`
	DoneAt            *time.Time      `json:"done_at,omitempty"`
	Note              string          `json:"note,omitempty"`
	MovedNote         string          `json:"moved_note,omitempty"`
	UnscheduledReason string          `json:"unscheduled_reason,omitempty"`
	CreatedByKind     string          `json:"created_by_kind"`
	CreatedByBotID    string          `json:"created_by_bot_id,omitempty"`
	OwnerTouchedAt    *time.Time      `json:"owner_touched_at,omitempty"`
	LastChangedBy     string          `json:"last_changed_by,omitempty"`
	ReminderSentAt    *time.Time      `json:"reminder_sent_at,omitempty"`
	Revision          int64           `json:"revision"`
	TrashedAt         *time.Time      `json:"trashed_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type CalendarSpaceTaskDue struct {
	TaskID   string `json:"task_id"`
	SpaceID  string `json:"space_id"`
	TeamID   string `json:"team_id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	DueOn    string `json:"due_on"`
	ReadOnly bool   `json:"read_only"`
}

type CalendarRangeResult struct {
	ServerTime    time.Time              `json:"server_time"`
	Settings      CalendarSettings       `json:"settings"`
	Events        []CalendarEvent        `json:"events"`
	Expanded      []CalendarEvent        `json:"expanded"`
	AssignedTasks []CalendarSpaceTaskDue `json:"assigned_tasks"`
	Suggestions   []CalendarChange       `json:"suggestions"`
	Shortfalls    []CalendarShortfall    `json:"shortfalls"`
}

type CreateCalendarEventInput struct {
	ID                string
	Kind              string
	Title             string
	StartAt           *time.Time
	EndAt             *time.Time
	DueAt             *time.Time
	AllDay            bool
	RecurrenceJSON    json.RawMessage
	Link              string
	SourceSite        string
	SourceID          string
	LinkedDueID       string
	LinkedTaskID      string
	AttachedPageID    string
	EstimatedMinutes  int
	Note              string
	MovedNote         string
	UnscheduledReason string
	ActorKind         string // "owner" or "bot"
	ActorBotID        string
	JobID             string
}

type UpdateCalendarEventInput struct {
	Title             *string
	StartAt           *time.Time
	EndAt             *time.Time
	DueAt             *time.Time
	AllDay            *bool
	RecurrenceJSON    json.RawMessage
	Link              *string
	LinkedDueID       *string
	LinkedTaskID      *string
	AttachedPageID    *string
	EstimatedMinutes  *int
	Done              *bool
	Note              *string
	MovedNote         *string
	UnscheduledReason *string
	ExpectedRevision  int64
	ActorKind         string
	ActorBotID        string
	JobID             string
}

type CalendarEventWriteResult struct {
	Event           *CalendarEvent  `json:"event"`
	Applied         bool            `json:"applied"`
	SuggestedChange *CalendarChange `json:"suggested_change,omitempty"`
	// ChangeID is what a Bot undoes, or what its owner accepts, by.
	ChangeID string `json:"change_id,omitempty"`
}

const calendarEventColumns = `id, owner_user_id, kind, title, start_at, end_at, due_at, all_day,
	recurrence_json, link, source_site, source_id, linked_due_id, linked_task_id, attached_page_id,
	estimated_minutes, done_at, note, moved_note, unscheduled_reason, created_by_kind, created_by_bot_id,
	owner_touched_at, last_changed_by, reminder_sent_at, revision, trashed_at, created_at, updated_at`

func defaultCalendarSettings(userID string) CalendarSettings {
	return CalendarSettings{
		OwnerUserID: userID,
		Timezone:    "UTC",
		UsableHours: []UsableHoursWindow{
			{Day: 1, Start: "09:00", End: "18:00"},
			{Day: 2, Start: "09:00", End: "18:00"},
			{Day: 3, Start: "09:00", End: "18:00"},
			{Day: 4, Start: "09:00", End: "18:00"},
			{Day: 5, Start: "09:00", End: "18:00"},
		},
		MaxSessionMinutes:     90,
		ReminderMinutesBefore: 15,
	}
}

func scanCalendarEvent(scanner interface{ Scan(...any) error }) (*CalendarEvent, error) {
	var (
		e                                                CalendarEvent
		rec                                              []byte
		startAt, endAt, dueAt, doneAt, touched, rem, trs sql.NullTime
	)
	if err := scanner.Scan(
		&e.ID, &e.OwnerUserID, &e.Kind, &e.Title, &startAt, &endAt, &dueAt, &e.AllDay,
		&rec, &e.Link, &e.SourceSite, &e.SourceID, &e.LinkedDueID, &e.LinkedTaskID, &e.AttachedPageID,
		&e.EstimatedMinutes, &doneAt, &e.Note, &e.MovedNote, &e.UnscheduledReason, &e.CreatedByKind, &e.CreatedByBotID,
		&touched, &e.LastChangedBy, &rem, &e.Revision, &trs, &e.CreatedAt, &e.UpdatedAt,
	); err != nil {
		return nil, err
	}
	e.RecurrenceJSON = json.RawMessage(rec)
	if startAt.Valid {
		t := startAt.Time
		e.StartAt = &t
	}
	if endAt.Valid {
		t := endAt.Time
		e.EndAt = &t
	}
	if dueAt.Valid {
		t := dueAt.Time
		e.DueAt = &t
	}
	if doneAt.Valid {
		t := doneAt.Time
		e.DoneAt = &t
	}
	if touched.Valid {
		t := touched.Time
		e.OwnerTouchedAt = &t
	}
	if rem.Valid {
		t := rem.Time
		e.ReminderSentAt = &t
	}
	if trs.Valid {
		t := trs.Time
		e.TrashedAt = &t
	}
	return &e, nil
}

func loadCalendarSettingsTx(ctx context.Context, tx *sql.Tx, userID string) (CalendarSettings, error) {
	s := defaultCalendarSettings(userID)
	var hoursRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT timezone, usable_hours_json, max_session_minutes, reminder_minutes_before, updated_at
		FROM owner_calendar_settings WHERE owner_user_id = $1`, userID).Scan(
		&s.Timezone, &hoursRaw, &s.MaxSessionMinutes, &s.ReminderMinutesBefore, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(hoursRaw, &s.UsableHours); err != nil {
		return s, err
	}
	return s, nil
}

func (db *Database) GetCalendarSettings(ctx context.Context, userID string) (*CalendarSettings, error) {
	var out CalendarSettings
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = loadCalendarSettingsTx(ctx, tx, userID)
		return err
	})
	return &out, err
}

func (db *Database) UpsertCalendarSettings(ctx context.Context, userID string, in CalendarSettingsInput) (*CalendarSettings, error) {
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" || len(tz) > 64 {
		return nil, ErrOwnerSyncInvalid
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	if in.MaxSessionMinutes < 15 || in.MaxSessionMinutes > 480 || in.ReminderMinutesBefore < 0 || in.ReminderMinutesBefore > 1440 {
		return nil, ErrOwnerSyncInvalid
	}
	for _, w := range in.UsableHours {
		if w.Day < 0 || w.Day > 6 || !hhmmPattern.MatchString(w.Start) || !hhmmPattern.MatchString(w.End) || w.Start >= w.End {
			return nil, ErrOwnerSyncInvalid
		}
	}
	hoursJSON, err := json.Marshal(in.UsableHours)
	if err != nil {
		return nil, err
	}
	var out CalendarSettings
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		var updatedAt time.Time
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO owner_calendar_settings (owner_user_id, timezone, usable_hours_json, max_session_minutes, reminder_minutes_before)
			VALUES ($1, $2, $3::jsonb, $4, $5)
			ON CONFLICT (owner_user_id) DO UPDATE SET
				timezone = EXCLUDED.timezone,
				usable_hours_json = EXCLUDED.usable_hours_json,
				max_session_minutes = EXCLUDED.max_session_minutes,
				reminder_minutes_before = EXCLUDED.reminder_minutes_before,
				updated_at = now()
			RETURNING updated_at
		`, userID, tz, string(hoursJSON), in.MaxSessionMinutes, in.ReminderMinutesBefore).Scan(&updatedAt); err != nil {
			return err
		}
		out = CalendarSettings{
			OwnerUserID: userID, Timezone: tz, UsableHours: in.UsableHours,
			MaxSessionMinutes: in.MaxSessionMinutes, ReminderMinutesBefore: in.ReminderMinutesBefore, UpdatedAt: updatedAt,
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicCalendar, ID: "settings"})
	})
	return &out, err
}

func (db *Database) ListCalendarRange(ctx context.Context, userID string, from, to time.Time) (*CalendarRangeResult, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return nil, ErrOwnerSyncInvalid
	}
	out := &CalendarRangeResult{
		Events:        []CalendarEvent{},
		Expanded:      []CalendarEvent{},
		AssignedTasks: []CalendarSpaceTaskDue{},
		Suggestions:   []CalendarChange{},
		Shortfalls:    []CalendarShortfall{},
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		settings, err := loadCalendarSettingsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		out.ServerTime = time.Now().UTC()
		out.Settings = settings
		loc := calendarLocation(settings.Timezone)
		rows, err := tx.QueryContext(ctx, `SELECT `+calendarEventColumns+`
			FROM owner_calendar_events
			WHERE owner_user_id = $1 AND trashed_at IS NULL AND (
				(start_at IS NOT NULL AND start_at < $3 AND COALESCE(end_at, start_at) >= $2)
				OR (due_at IS NOT NULL AND due_at >= $2 AND due_at <= $3)
				OR recurrence_json <> '{}'::jsonb
			)
			ORDER BY COALESCE(start_at, due_at, created_at) ASC, id ASC`, userID, from.UTC(), to.UTC())
		if err != nil {
			return err
		}
		for rows.Next() {
			ev, err := scanCalendarEvent(rows)
			if err != nil {
				rows.Close()
				return err
			}
			out.Events = append(out.Events, *ev)
			if len(bytes.TrimSpace(ev.RecurrenceJSON)) > 2 {
				out.Expanded = append(out.Expanded, ExpandCalendarRecurrence(*ev, from, to, loc)...)
			}
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		taskRows, err := tx.QueryContext(ctx, `
			SELECT t.id, t.space_id, t.team_id, t.title, t.status, t.priority, to_char(t.due_on, 'YYYY-MM-DD')
			FROM space_tasks t
			JOIN space_members sm ON sm.space_id = t.space_id AND sm.user_id = $1
			WHERE t.assignee_user_id = $1 AND t.archived_at IS NULL AND NOT misty_run_hides('team', t.team_id, $1)
			  AND t.status NOT IN ('done', 'canceled')
			  AND t.due_on IS NOT NULL AND t.due_on >= $2::date AND t.due_on <= $3::date
			ORDER BY t.due_on ASC, t.id ASC
		`, userID, from.UTC().Format("2006-01-02"), to.UTC().Format("2006-01-02"))
		if err != nil {
			return err
		}
		for taskRows.Next() {
			var td CalendarSpaceTaskDue
			td.ReadOnly = true
			if err := taskRows.Scan(&td.TaskID, &td.SpaceID, &td.TeamID, &td.Title, &td.Status, &td.Priority, &td.DueOn); err != nil {
				taskRows.Close()
				return err
			}
			out.AssignedTasks = append(out.AssignedTasks, td)
		}
		if err := cmp.Or(taskRows.Err(), taskRows.Close()); err != nil {
			return err
		}
		if out.AssignedTasks, err = runAssignedTasksTx(ctx, tx, out.AssignedTasks); err != nil {
			return err
		}
		sugRows, err := tx.QueryContext(ctx, `SELECT `+calendarChangeColumns+`
			FROM history
			WHERE about = 'calendar' AND owner_user_id = $1 AND state = 'suggested'
			ORDER BY created_at DESC, id DESC LIMIT 100`, userID)
		if err != nil {
			return err
		}
		for sugRows.Next() {
			c, err := scanCalendarChange(sugRows)
			if err != nil {
				sugRows.Close()
				return err
			}
			out.Suggestions = append(out.Suggestions, *c)
		}
		if err := cmp.Or(sugRows.Err(), sugRows.Close()); err != nil {
			return err
		}
		allEvents, err := loadOwnerCalendarEventsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		out.Shortfalls = CalculateShortfalls(time.Now().UTC(), settings, allEvents)
		return nil
	})
	return out, err
}

// calendarRepeat is how an item repeats, as recurrence_json keeps it.
type calendarRepeat struct {
	Freq      string `json:"freq"`
	Interval  int    `json:"interval"`
	ByWeekday []int  `json:"by_weekday"`
	Until     string `json:"until"`
	Count     int    `json:"count"`
	// Skip lists the days, in the calendar's time zone, whose repeat was removed or became its own item.
	Skip []string `json:"skip"`
}

func (r calendarRepeat) skips(at time.Time, loc *time.Location) bool {
	return slices.Contains(r.Skip, at.In(loc).Format(time.DateOnly))
}

func calendarLocation(timezone string) *time.Location {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// ExpandCalendarRecurrence expands a recurring event's occurrences overlapping [from, to], each at the
// same time of day in the calendar's time zone.
func ExpandCalendarRecurrence(ev CalendarEvent, from, to time.Time, loc *time.Location) []CalendarEvent {
	if ev.StartAt == nil {
		return nil
	}
	var rule calendarRepeat
	if json.Unmarshal(ev.RecurrenceJSON, &rule) != nil || rule.Freq == "" {
		return nil
	}
	interval := max(1, rule.Interval)
	var until *time.Time
	if rule.Until != "" {
		if parsed, err := time.Parse(time.RFC3339, rule.Until); err == nil {
			until = &parsed
		}
	}
	dur := time.Hour
	if ev.EndAt != nil && ev.EndAt.After(*ev.StartAt) {
		dur = ev.EndAt.Sub(*ev.StartAt)
	}
	start := ev.StartAt.In(loc)
	year, month, day := start.Date()
	weekdays := []int{}
	for _, weekday := range rule.ByWeekday {
		weekdays = append(weekdays, ((weekday%7)+7)%7)
	}
	if len(weekdays) == 0 {
		weekdays = append(weekdays, int(start.Weekday()))
	}
	slices.Sort(weekdays)
	weekdays = slices.Compact(weekdays)

	out := []CalendarEvent{}
	count := 0
	// add reports whether there can be more after the occurrence on this day.
	add := func(year int, month time.Month, day int) bool {
		at := time.Date(year, month, day, start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), loc).UTC()
		if at.Before(*ev.StartAt) {
			return true
		}
		if at.After(to) || (until != nil && at.After(*until)) || (rule.Count > 0 && count >= rule.Count) {
			return false
		}
		count++
		end := at.Add(dur)
		if !end.Before(from) && at.Before(to) && !rule.skips(at, loc) {
			copyEv := ev
			copyEv.StartAt, copyEv.EndAt = &at, &end
			out = append(out, copyEv)
		}
		return true
	}
	for step := 0; step < maxCalendarRepeatSteps && len(out) < maxCalendarExpandEvents; step++ {
		switch strings.ToLower(rule.Freq) {
		case "daily":
			if !add(year, month, day+step*interval) {
				return out
			}
		case "weekly":
			sunday := day - int(start.Weekday()) + step*interval*7
			for _, weekday := range weekdays {
				if !add(year, month, sunday+weekday) {
					return out
				}
			}
		case "monthly":
			// A month without this day has it on its last.
			last := time.Date(year, month+time.Month(step*interval)+1, 0, 0, 0, 0, 0, time.UTC)
			if !add(last.Year(), last.Month(), min(day, last.Day())) {
				return out
			}
		default:
			return out
		}
	}
	return out
}
