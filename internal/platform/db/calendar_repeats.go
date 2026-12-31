package db

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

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
		case "yearly":
			// The 29th of February is on the 28th in the years without one.
			last := time.Date(year+step*interval, month+1, 0, 0, 0, 0, 0, time.UTC)
			if !add(last.Year(), last.Month(), min(day, last.Day())) {
				return out
			}
		default:
			return out
		}
	}
	return out
}
