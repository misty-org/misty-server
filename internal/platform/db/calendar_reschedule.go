package db

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type TimeInterval struct {
	Start time.Time
	End   time.Time
}

type CalendarAvailabilitySlot struct {
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
	Minutes int       `json:"minutes"`
}

type CalendarAvailabilityResult struct {
	Timezone   string                     `json:"timezone"`
	Slots      []CalendarAvailabilitySlot `json:"slots"`
	Shortfalls []CalendarShortfall        `json:"shortfalls"`
}

type CalendarShortfall struct {
	DueItemID         string    `json:"due_item_id"`
	Title             string    `json:"title"`
	DueAt             time.Time `json:"due_at"`
	EstimatedMinutes  int       `json:"estimated_minutes"`
	PlannedMinutes    int       `json:"planned_minutes"`
	UnplannedMinutes  int       `json:"unplanned_minutes"`
	FreeUsableMinutes int       `json:"free_usable_minutes"`
	ShortfallMinutes  int       `json:"shortfall_minutes"`
	Fits              bool      `json:"fits"`
}

type RescheduleDecision struct {
	Action            string // "move", "unscheduled", "suggest", "suggest_unscheduled"
	NewStart          *time.Time
	NewEnd            *time.Time
	MovedNote         string
	UnscheduledReason string
}

type CalendarReminder struct {
	EventID     string    `json:"event_id"`
	OwnerUserID string    `json:"owner_user_id"`
	Kind        string    `json:"kind"`
	Title       string    `json:"title"`
	StartAt     time.Time `json:"start_at"`
}

type LateAutomationNotice struct {
	AutomationID string    `json:"automation_id"`
	OwnerUserID  string    `json:"owner_user_id"`
	BotID        string    `json:"bot_id"`
	Name         string    `json:"name"`
	LateAfter    time.Time `json:"late_after"`
}

func parseHHMM(hhmm string) (int, int) {
	parts := strings.Split(hhmm, ":")
	if len(parts) != 2 {
		return 0, 0
	}
	h, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	return h, m
}

func MergeTimeIntervals(intervals []TimeInterval) []TimeInterval {
	valid := make([]TimeInterval, 0, len(intervals))
	for _, iv := range intervals {
		if iv.End.After(iv.Start) {
			valid = append(valid, TimeInterval{Start: iv.Start.UTC(), End: iv.End.UTC()})
		}
	}
	if len(valid) == 0 {
		return nil
	}
	sort.Slice(valid, func(i, j int) bool {
		if valid[i].Start.Equal(valid[j].Start) {
			return valid[i].End.Before(valid[j].End)
		}
		return valid[i].Start.Before(valid[j].Start)
	})
	merged := []TimeInterval{valid[0]}
	for _, iv := range valid[1:] {
		last := &merged[len(merged)-1]
		if !iv.Start.After(last.End) {
			if iv.End.After(last.End) {
				last.End = iv.End
			}
		} else {
			merged = append(merged, iv)
		}
	}
	return merged
}

func subtractBusyIntervals(window TimeInterval, busy []TimeInterval) []TimeInterval {
	if !window.End.After(window.Start) {
		return nil
	}
	free := []TimeInterval{window}
	for _, b := range MergeTimeIntervals(busy) {
		next := make([]TimeInterval, 0, len(free))
		for _, f := range free {
			if !b.End.After(f.Start) || !b.Start.Before(f.End) {
				next = append(next, f)
				continue
			}
			if b.Start.After(f.Start) {
				next = append(next, TimeInterval{Start: f.Start, End: b.Start})
			}
			if b.End.Before(f.End) {
				next = append(next, TimeInterval{Start: b.End, End: f.End})
			}
		}
		free = next
		if len(free) == 0 {
			break
		}
	}
	return free
}

func usableWindowsInRange(from, to time.Time, settings CalendarSettings) []TimeInterval {
	if !to.After(from) || len(settings.UsableHours) == 0 {
		return nil
	}
	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		loc = time.UTC
	}
	startLocal := from.In(loc)
	endLocal := to.In(loc)
	dayCursor := time.Date(startLocal.Year(), startLocal.Month(), startLocal.Day(), 0, 0, 0, 0, loc)
	lastDay := time.Date(endLocal.Year(), endLocal.Month(), endLocal.Day(), 0, 0, 0, 0, loc)
	windows := []TimeInterval{}
	for !dayCursor.After(lastDay) {
		wd := int(dayCursor.Weekday())
		for _, wh := range settings.UsableHours {
			if wh.Day != wd {
				continue
			}
			sh, sm := parseHHMM(wh.Start)
			eh, em := parseHHMM(wh.End)
			ws := time.Date(dayCursor.Year(), dayCursor.Month(), dayCursor.Day(), sh, sm, 0, 0, loc).UTC()
			we := time.Date(dayCursor.Year(), dayCursor.Month(), dayCursor.Day(), eh, em, 0, 0, loc).UTC()
			if ws.Before(from.UTC()) {
				ws = from.UTC()
			}
			if we.After(to.UTC()) {
				we = to.UTC()
			}
			if we.After(ws) {
				windows = append(windows, TimeInterval{Start: ws, End: we})
			}
		}
		dayCursor = dayCursor.AddDate(0, 0, 1)
	}
	return MergeTimeIntervals(windows)
}

// FindNextFreeSlot finds the earliest non-overlapping usable slot of length >= duration in [after, deadline].
func FindNextFreeSlot(after time.Time, deadline *time.Time, duration time.Duration, settings CalendarSettings, busy []TimeInterval) (TimeInterval, bool) {
	if duration <= 0 {
		duration = 30 * time.Minute
	}
	endBound := after.UTC().AddDate(0, 0, 30)
	if deadline != nil {
		endBound = deadline.UTC()
	}
	if !endBound.After(after.UTC()) {
		return TimeInterval{}, false
	}
	mergedBusy := MergeTimeIntervals(busy)
	for _, w := range usableWindowsInRange(after.UTC(), endBound, settings) {
		for _, gap := range subtractBusyIntervals(w, mergedBusy) {
			if gap.End.Sub(gap.Start) >= duration {
				return TimeInterval{Start: gap.Start, End: gap.Start.Add(duration)}, true
			}
		}
	}
	return TimeInterval{}, false
}

// FreeUsableMinutes returns total free usable minutes in [from, to] excluding busy intervals.
func FreeUsableMinutes(from, to time.Time, settings CalendarSettings, busy []TimeInterval) int {
	mergedBusy := MergeTimeIntervals(busy)
	total := 0
	for _, w := range usableWindowsInRange(from.UTC(), to.UTC(), settings) {
		for _, gap := range subtractBusyIntervals(w, mergedBusy) {
			total += int(gap.End.Sub(gap.Start).Minutes())
		}
	}
	return total
}

// CalculateShortfalls computes deterministic shortfall metrics for open due_items without using AI.
func CalculateShortfalls(now time.Time, settings CalendarSettings, events []CalendarEvent) []CalendarShortfall {
	now = now.UTC()
	busy := make([]TimeInterval, 0, len(events))
	sessionsByDue := map[string][]TimeInterval{}
	for _, ev := range events {
		if ev.TrashedAt != nil {
			continue
		}
		if ev.StartAt != nil && ev.EndAt != nil && ev.EndAt.After(*ev.StartAt) && ev.DoneAt == nil {
			iv := TimeInterval{Start: ev.StartAt.UTC(), End: ev.EndAt.UTC()}
			if ev.Kind == "event" || ev.Kind == "work_session" {
				busy = append(busy, iv)
			}
			if ev.Kind == "work_session" && ev.LinkedDueID != "" {
				sessionsByDue[ev.LinkedDueID] = append(sessionsByDue[ev.LinkedDueID], iv)
			}
		}
	}
	shortfalls := []CalendarShortfall{}
	for _, ev := range events {
		if ev.TrashedAt != nil || ev.DoneAt != nil || ev.Kind != "due_item" || ev.DueAt == nil || ev.EstimatedMinutes <= 0 {
			continue
		}
		dueAt := ev.DueAt.UTC()
		// Clip linked sessions to [min, dueAt] and merge overlaps so overlapping work_sessions never double-count.
		clipped := []TimeInterval{}
		for _, s := range sessionsByDue[ev.ID] {
			end := s.End
			if end.After(dueAt) {
				end = dueAt
			}
			if end.After(s.Start) {
				clipped = append(clipped, TimeInterval{Start: s.Start, End: end})
			}
		}
		plannedMin := 0
		for _, m := range MergeTimeIntervals(clipped) {
			plannedMin += int(m.End.Sub(m.Start).Minutes())
		}
		unplanned := max(0, ev.EstimatedMinutes-plannedMin)
		freeMin := 0
		if dueAt.After(now) {
			freeMin = FreeUsableMinutes(now, dueAt, settings, busy)
		}
		shortfall := max(0, unplanned-freeMin)
		shortfalls = append(shortfalls, CalendarShortfall{
			DueItemID:         ev.ID,
			Title:             ev.Title,
			DueAt:             dueAt,
			EstimatedMinutes:  ev.EstimatedMinutes,
			PlannedMinutes:    plannedMin,
			UnplannedMinutes:  unplanned,
			FreeUsableMinutes: freeMin,
			ShortfallMinutes:  shortfall,
			Fits:              shortfall == 0,
		})
	}
	sort.Slice(shortfalls, func(i, j int) bool {
		return shortfalls[i].DueAt.Before(shortfalls[j].DueAt)
	})
	return shortfalls
}

func loadOwnerCalendarEventsTx(ctx context.Context, tx *sql.Tx, userID string) ([]CalendarEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+calendarEventColumns+`
		FROM owner_calendar_events WHERE owner_user_id = $1 AND trashed_at IS NULL`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []CalendarEvent{}
	for rows.Next() {
		ev, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *ev)
	}
	return events, rows.Err()
}

func (db *Database) ComputeCalendarShortfalls(ctx context.Context, userID string, now time.Time) ([]CalendarShortfall, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out []CalendarShortfall
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		settings, err := loadCalendarSettingsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		events, err := loadOwnerCalendarEventsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		out = CalculateShortfalls(now, settings, events)
		return nil
	})
	return out, err
}

// ComputeAvailabilitySlots computes free usable slots in [from, to] minus non-trashed busy events,
// filtering to gaps of at least minMinutes.
func ComputeAvailabilitySlots(from, to time.Time, minMinutes int, settings CalendarSettings, events []CalendarEvent) []CalendarAvailabilitySlot {
	from, to = from.UTC(), to.UTC()
	if !to.After(from) {
		return []CalendarAvailabilitySlot{}
	}
	busy := make([]TimeInterval, 0, len(events))
	loc := calendarLocation(settings.Timezone)
	for _, ev := range events {
		if ev.TrashedAt != nil || ev.DoneAt != nil {
			continue
		}
		if ev.Kind != "event" && ev.Kind != "work_session" {
			continue
		}
		if len(bytes.TrimSpace(ev.RecurrenceJSON)) > 2 {
			for _, occ := range ExpandCalendarRecurrence(ev, from, to, loc) {
				if occ.StartAt != nil && occ.EndAt != nil && occ.EndAt.After(*occ.StartAt) {
					busy = append(busy, TimeInterval{Start: occ.StartAt.UTC(), End: occ.EndAt.UTC()})
				}
			}
			continue
		}
		if ev.StartAt != nil && ev.EndAt != nil && ev.EndAt.After(*ev.StartAt) {
			busy = append(busy, TimeInterval{Start: ev.StartAt.UTC(), End: ev.EndAt.UTC()})
		}
	}
	mergedBusy := MergeTimeIntervals(busy)
	slots := []CalendarAvailabilitySlot{}
	for _, w := range usableWindowsInRange(from, to, settings) {
		for _, gap := range subtractBusyIntervals(w, mergedBusy) {
			mins := int(gap.End.Sub(gap.Start).Minutes())
			if mins <= 0 || (minMinutes > 0 && mins < minMinutes) {
				continue
			}
			slots = append(slots, CalendarAvailabilitySlot{
				StartAt: gap.Start,
				EndAt:   gap.End,
				Minutes: mins,
			})
		}
	}
	return slots
}

func (db *Database) ComputeCalendarAvailability(ctx context.Context, userID string, from, to time.Time, minMinutes int) (*CalendarAvailabilityResult, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) || minMinutes < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *CalendarAvailabilityResult
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		settings, err := loadCalendarSettingsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		events, err := loadOwnerCalendarEventsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		out = &CalendarAvailabilityResult{
			Timezone:   settings.Timezone,
			Slots:      ComputeAvailabilitySlots(from, to, minMinutes, settings, events),
			Shortfalls: CalculateShortfalls(time.Now().UTC(), settings, events),
		}
		return nil
	})
	return out, err
}

// PlanMissedSessionReschedule applies the deterministic fixed-rule missed-session policy (NO AI).
func PlanMissedSessionReschedule(now time.Time, settings CalendarSettings, missed CalendarEvent, dueAt *time.Time, busy []TimeInterval) RescheduleDecision {
	dur := 60 * time.Minute
	if missed.StartAt != nil && missed.EndAt != nil && missed.EndAt.After(*missed.StartAt) {
		dur = missed.EndAt.Sub(*missed.StartAt)
	}
	if maxDur := time.Duration(settings.MaxSessionMinutes) * time.Minute; maxDur > 0 && dur > maxDur {
		dur = maxDur
	}
	slot, found := FindNextFreeSlot(now.UTC(), dueAt, dur, settings, busy)
	untouchedBot := missed.Kind == "work_session" && missed.CreatedByKind == "bot" && missed.OwnerTouchedAt == nil

	if !found {
		if untouchedBot {
			return RescheduleDecision{Action: "unscheduled", UnscheduledReason: "Doesn't fit before due date"}
		}
		return RescheduleDecision{Action: "suggest_unscheduled", UnscheduledReason: "Doesn't fit before due date"}
	}
	s, e := slot.Start, slot.End
	if untouchedBot {
		loc, err := time.LoadLocation(settings.Timezone)
		if err != nil {
			loc = time.UTC
		}
		oldLabel := "earlier"
		if missed.StartAt != nil {
			oldLabel = missed.StartAt.In(loc).Format("Mon Jan 2 15:04")
		}
		return RescheduleDecision{
			Action:    "move",
			NewStart:  &s,
			NewEnd:    &e,
			MovedNote: fmt.Sprintf("Moved automatically from %s because it was missed", oldLabel),
		}
	}
	return RescheduleDecision{
		Action:    "suggest",
		NewStart:  &s,
		NewEnd:    &e,
		MovedNote: "Suggested new time because the session was missed",
	}
}
