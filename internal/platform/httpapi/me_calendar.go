package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func GetCalendarSettings(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		settings, err := database.GetCalendarSettings(r.Context(), userID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, settings)
	}
}

func PutCalendarSettings(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body db.CalendarSettingsInput
		if decodeJSON(w, r, &body) != nil {
			return
		}
		settings, err := database.UpsertCalendarSettings(r.Context(), userID, body)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, settings)
	}
}

func ListCalendarRange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		from, errF := time.Parse(time.RFC3339, q.Get("from"))
		to, errT := time.Parse(time.RFC3339, q.Get("to"))
		if errF != nil || errT != nil {
			writeBotError(w, db.ErrOwnerSyncInvalid, nil)
			return
		}
		result, err := database.ListCalendarRange(r.Context(), userID, from, to)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, result)
	}
}

func CreateCalendarEvent(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID                string          `json:"id"`
			EventID           string          `json:"event_id"`
			Kind              string          `json:"kind"`
			Title             string          `json:"title"`
			StartAt           *time.Time      `json:"start_at"`
			EndAt             *time.Time      `json:"end_at"`
			DueAt             *time.Time      `json:"due_at"`
			AllDay            bool            `json:"all_day"`
			RecurrenceJSON    json.RawMessage `json:"recurrence_json"`
			Recurrence        json.RawMessage `json:"recurrence"`
			Link              string          `json:"link"`
			SourceSite        string          `json:"source_site"`
			SourceID          string          `json:"source_id"`
			LinkedDueID       string          `json:"linked_due_id"`
			LinkedTaskID      string          `json:"linked_task_id"`
			AttachedPageID    string          `json:"attached_page_id"`
			EstimatedMinutes  int             `json:"estimated_minutes"`
			Note              string          `json:"note"`
			MovedNote         string          `json:"moved_note"`
			UnscheduledReason string          `json:"unscheduled_reason"`
		}
		if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
			return
		}
		actorKind, actorBotID, jobID := "owner", "", ""
		if rp != nil {
			actorKind, actorBotID, jobID = "bot", rp.BotID, rp.JobID
		}
		res, err := database.CreateCalendarEvent(r.Context(), userID, db.CreateCalendarEventInput{
			ID: firstNonEmpty(body.ID, body.EventID), Kind: body.Kind, Title: body.Title, StartAt: body.StartAt, EndAt: body.EndAt,
			DueAt: body.DueAt, AllDay: body.AllDay, RecurrenceJSON: firstRawJSON(body.RecurrenceJSON, body.Recurrence),
			Link: body.Link, SourceSite: body.SourceSite, SourceID: body.SourceID,
			LinkedDueID: body.LinkedDueID, LinkedTaskID: body.LinkedTaskID, AttachedPageID: body.AttachedPageID,
			EstimatedMinutes: body.EstimatedMinutes, Note: body.Note,
			MovedNote: body.MovedNote, UnscheduledReason: body.UnscheduledReason,
			ActorKind: actorKind, ActorBotID: actorBotID, JobID: jobID,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, res)
	}
}

func UpdateCalendarEvent(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID                string          `json:"id"`
			EventID           string          `json:"event_id"`
			Title             *string         `json:"title"`
			StartAt           *time.Time      `json:"start_at"`
			EndAt             *time.Time      `json:"end_at"`
			DueAt             *time.Time      `json:"due_at"`
			AllDay            *bool           `json:"all_day"`
			RecurrenceJSON    json.RawMessage `json:"recurrence_json"`
			Recurrence        json.RawMessage `json:"recurrence"`
			Link              *string         `json:"link"`
			LinkedDueID       *string         `json:"linked_due_id"`
			LinkedTaskID      *string         `json:"linked_task_id"`
			AttachedPageID    *string         `json:"attached_page_id"`
			EstimatedMinutes  *int            `json:"estimated_minutes"`
			Done              *bool           `json:"done"`
			Note              *string         `json:"note"`
			MovedNote         *string         `json:"moved_note"`
			UnscheduledReason *string         `json:"unscheduled_reason"`
			ExpectedRevision  int64           `json:"expected_revision"`
			Revision          int64           `json:"revision"`
		}
		if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
			return
		}
		actorKind, actorBotID, jobID := "owner", "", ""
		if rp != nil {
			actorKind, actorBotID, jobID = "bot", rp.BotID, rp.JobID
		}
		res, err := database.UpdateCalendarEvent(r.Context(), userID, chi.URLParam(r, "eventID"), db.UpdateCalendarEventInput{
			Title: body.Title, StartAt: body.StartAt, EndAt: body.EndAt, DueAt: body.DueAt, AllDay: body.AllDay,
			RecurrenceJSON: firstRawJSON(body.RecurrenceJSON, body.Recurrence), Link: body.Link, LinkedDueID: body.LinkedDueID,
			LinkedTaskID: body.LinkedTaskID, AttachedPageID: body.AttachedPageID,
			EstimatedMinutes: body.EstimatedMinutes, Done: body.Done, Note: body.Note,
			MovedNote: body.MovedNote, UnscheduledReason: body.UnscheduledReason,
			ExpectedRevision: firstPositiveInt64(body.ExpectedRevision, body.Revision),
			ActorKind:        actorKind, ActorBotID: actorBotID, JobID: jobID,
		})
		if err != nil {
			var cur any
			if res != nil {
				cur = res.Event
			}
			writeBotError(w, err, cur)
			return
		}
		status := http.StatusOK
		if !res.Applied {
			status = http.StatusAccepted
		}
		writeJSON(w, status, res)
	}
}

func TrashCalendarEvent(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		rev, _ := strconv.ParseInt(r.URL.Query().Get("expected_revision"), 10, 64)
		actorKind, actorBotID, jobID := "owner", "", ""
		if rp != nil {
			actorKind, actorBotID, jobID = "bot", rp.BotID, rp.JobID
		}
		res, err := database.TrashCalendarEvent(r.Context(), userID, chi.URLParam(r, "eventID"), actorKind, actorBotID, jobID, rev)
		if err != nil {
			var cur any
			if res != nil {
				cur = res.Event
			}
			writeBotError(w, err, cur)
			return
		}
		if !res.Applied {
			writeJSON(w, http.StatusAccepted, res)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RestoreCalendarEvent(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		actorKind, actorBotID, jobID := "owner", "", ""
		if rp != nil {
			actorKind, actorBotID, jobID = "bot", rp.BotID, rp.JobID
		}
		ev, err := database.RestoreCalendarEvent(r.Context(), userID, chi.URLParam(r, "eventID"), actorKind, actorBotID, jobID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, ev)
	}
}

func ListCalendarChanges(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		changes, err := database.ListCalendarChanges(r.Context(), userID, r.URL.Query().Get("state"), limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"changes": changes})
	}
}

func AcceptCalendarSuggestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		change, err := database.AcceptCalendarSuggestion(r.Context(), userID, chi.URLParam(r, "changeID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, change)
	}
}

func DeclineCalendarSuggestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		change, err := database.DeclineCalendarSuggestion(r.Context(), userID, chi.URLParam(r, "changeID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, change)
	}
}

func UndoCalendarChange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		result, err := database.UndoCalendarChange(r.Context(), userID, chi.URLParam(r, "changeID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func GetCalendarShortfalls(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		shortfalls, err := database.ComputeCalendarShortfalls(r.Context(), userID, time.Now().UTC())
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"shortfalls": shortfalls})
	}
}

func GetCalendarAvailability(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		now := time.Now().UTC()
		from := now
		if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
			parsed, err := time.Parse(time.RFC3339, rawFrom)
			if err != nil {
				writeBotError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			from = parsed
		}
		to := from.AddDate(0, 0, 7)
		if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
			parsed, err := time.Parse(time.RFC3339, rawTo)
			if err != nil {
				writeBotError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			to = parsed
		}
		minMinutes := 0
		if rawMin := strings.TrimSpace(q.Get("min_minutes")); rawMin != "" {
			parsed, err := strconv.Atoi(rawMin)
			if err != nil || parsed < 0 {
				writeBotError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			minMinutes = parsed
		}
		result, err := database.ComputeCalendarAvailability(r.Context(), userID, from, to, minMinutes)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, result)
	}
}
