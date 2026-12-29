package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstRawJSON(values ...json.RawMessage) json.RawMessage {
	for _, v := range values {
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return v
		}
	}
	return nil
}

func firstPositiveInt64(values ...int64) int64 {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

func GetOwnerBot(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A Bot may see who else there is, as in the list of them, or it couldn't ask another for anything.
		userID, _, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		bots, err := database.ListOwnerBots(r.Context(), userID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		for _, bot := range bots {
			if bot.ID == botID {
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, bot)
				return
			}
		}
		writeBotError(w, db.ErrOwnerSyncNotFound, nil)
	}
}

func GetBotAutomation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		autoID := chi.URLParam(r, "automationID")
		auto, err := database.GetBotAutomation(r.Context(), userID, autoID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if !rp.allowsBot(auto.BotID) {
			refuseRunPass(w)
			return
		}
		runs, _ := database.ListAutomationRuns(r.Context(), userID, autoID, 20)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"automation": auto, "runs": runs})
	}
}

// allowsAutomation keeps a Bot's run to its own schedules.
func allowsAutomation(w http.ResponseWriter, r *http.Request, database *db.Database, rp *RunPassContext, automationID string) bool {
	if rp == nil || rp.BotID == "" {
		return true
	}
	found, err := database.GetBotAutomation(r.Context(), rp.OwnerUserID, automationID)
	if err != nil {
		writeBotError(w, err, nil)
		return false
	}
	if !rp.allowsBot(found.BotID) {
		refuseRunPass(w)
		return false
	}
	return true
}

func SetBotAutomationEnabled(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		autoID := chi.URLParam(r, "automationID")
		if !allowsAutomation(w, r, database, rp, autoID) {
			return
		}
		var body struct {
			Enabled          bool  `json:"enabled"`
			ExpectedRevision int64 `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		actor := "owner"
		if rp != nil {
			actor = "bot"
		}
		auto, err := database.UpdateBotAutomation(r.Context(), userID, autoID, db.UpdateBotAutomationInput{
			Enabled:          &body.Enabled,
			ExpectedRevision: body.ExpectedRevision,
			ActorKind:        actor,
		})
		if err != nil {
			writeBotError(w, err, auto)
			return
		}
		writeJSON(w, http.StatusOK, auto)
	}
}

func RestoreBotAutomation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok || !allowsAutomation(w, r, database, rp, chi.URLParam(r, "automationID")) {
			return
		}
		auto, err := database.RestoreBotAutomation(r.Context(), userID, chi.URLParam(r, "automationID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, auto)
	}
}

func RunBotAutomationNow(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		autoID := chi.URLParam(r, "automationID")
		if !allowsAutomation(w, r, database, rp, autoID) {
			return
		}
		run, err := database.RunBotAutomationNow(r.Context(), userID, autoID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if realtime != nil {
			if target, err := database.HostControlTarget(r.Context(), userID, run.DeviceID); err == nil && target.Known {
				realtime.wakeHost(target)
			}
		}
		writeJSON(w, http.StatusCreated, run)
	}
}

func MoveQueuedMessage(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, from, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		id, ok := queuedID(w, r, "messageID")
		if !ok {
			return
		}
		var body struct {
			TargetDeviceID string `json:"target_device_id"`
			Op             string `json:"op"`
			Args           string `json:"args"`
			Proof          string `json:"proof"`
		}
		if decodeJSONUpTo(w, r, &body, 3*db.MaxQueuedMessageArgs) != nil {
			return
		}
		target := strings.ToLower(strings.TrimSpace(body.TargetDeviceID))
		op := strings.TrimSpace(body.Op)
		if op == "" {
			op = db.OpConversationMessage
		}
		if !db.ValidDeviceID(target) || len(body.Args) > db.MaxQueuedMessageArgs || !json.Valid([]byte(body.Args)) {
			writeQueueError(w, db.ErrOwnerSyncInvalid)
			return
		}
		if _, err := security.VerifyHostProof(body.Proof, security.HostRequest{
			RequestID: id, Target: target, Op: op, Args: []byte(body.Args),
		}, from.JKT, time.Now(), nil); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "invalid_proof"})
			return
		}
		if !mayReachDevice(w, r, database, userID, from, target) {
			return
		}
		found, err := database.HostControlTarget(r.Context(), userID, target)
		switch {
		case err != nil:
			writeQueueError(w, err)
			return
		case !found.Known:
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "unknown_device"})
			return
		case !found.RemoteControl && from.DeviceID != target:
			writeJSON(w, http.StatusConflict, map[string]string{"code": "remote_control_off"})
			return
		}
		if err := database.MoveQueuedMessage(r.Context(), userID, id, target, from.DeviceID, from.JKT, body.Args, strings.TrimSpace(body.Proof)); err != nil {
			writeQueueError(w, err)
			return
		}
		if realtime != nil {
			realtime.wakeHost(found)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func RequestMemoryFilePublic(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		fileID := strings.TrimSpace(chi.URLParam(r, "fileID"))
		var body struct {
			ExpectedVersion int64  `json:"expected_version"`
			Reason          string `json:"reason"`
			BotID           string `json:"bot_id"`
			JobID           string `json:"job_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		file, err := database.GetMemoryFile(r.Context(), userID, fileID)
		if err != nil {
			writeMemoryFileError(w, err, nil)
			return
		}
		if rp != nil {
			if file.SpaceID == nil || *file.SpaceID == "" || !RunPassAllowsSpace(rp, *file.SpaceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
				return
			}
			decision, err := database.CheckRun(r.Context(), rp.Run, db.RunRequest{
				Tool: "memory.remember", SpaceID: *file.SpaceID, Audience: agentrules.Space,
			})
			if err != nil {
				writeRunDecisionError(w, err)
				return
			}
			if decision.Decision == agentrules.DecidedNo || decision.Decision == agentrules.DecidedReadFirst || decision.Decision == agentrules.DecidedLimit {
				writeRunRefusal(w, decision)
				return
			}
		}
		if body.ExpectedVersion > 0 && file.Version != body.ExpectedVersion {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "version_conflict", "current": file})
			return
		}
		botID, jobID, runID, spaceID := body.BotID, body.JobID, "", ""
		if file.SpaceID != nil {
			spaceID = *file.SpaceID
		}
		if rp != nil {
			botID, jobID, runID = rp.BotID, rp.JobID, rp.Run.ID
		}
		details, _ := json.Marshal(map[string]any{
			"file_id":          file.ID,
			"space_id":         file.SpaceID,
			"path":             file.Path,
			"expected_version": file.Version,
			"reason":           body.Reason,
		})
		q, err := database.CreateBotQuestion(r.Context(), userID, db.CreateBotQuestionInput{
			BotID:         botID,
			JobID:         jobID,
			RunID:         runID,
			Page:          agentrules.Memory,
			Rule:          agentrules.Read,
			SpaceID:       spaceID,
			Action:        "memory.request_public",
			Summary:       firstNonEmpty(body.Reason, "Make memory file public: "+file.Path),
			DetailsJSON:   details,
			Audience:      "space_members",
			TargetVersion: file.Version,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		tellAgents(r.Context(), database, userID, true)
		writeJSON(w, http.StatusCreated, map[string]any{"question": q, "file_id": file.ID, "version": file.Version})
	}
}

func ApplyCalendarChanges(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Note  string `json:"note"`
			Items []struct {
				Op                string          `json:"op"` // create | update | trash | restore
				ID                string          `json:"id"`
				EventID           string          `json:"event_id"`
				Kind              string          `json:"kind"`
				Title             *string         `json:"title"`
				StartAt           *time.Time      `json:"start_at"`
				EndAt             *time.Time      `json:"end_at"`
				DueAt             *time.Time      `json:"due_at"`
				AllDay            *bool           `json:"all_day"`
				RecurrenceJSON    json.RawMessage `json:"recurrence_json"`
				Recurrence        json.RawMessage `json:"recurrence"`
				Link              *string         `json:"link"`
				SourceSite        string          `json:"source_site"`
				SourceID          string          `json:"source_id"`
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
			} `json:"items"`
		}
		if decodeJSONUpTo(w, r, &body, 128<<10) != nil {
			return
		}
		actorKind, actorBotID, jobID := "owner", "", ""
		if rp != nil {
			actorKind, actorBotID, jobID = "bot", rp.BotID, rp.JobID
		}
		results := make([]any, 0, len(body.Items))
		// All of them are made, or none.
		err := database.Together(r.Context(), func(ctx context.Context) error {
			for _, item := range body.Items {
				itemID := firstNonEmpty(item.ID, item.EventID)
				recJSON := firstRawJSON(item.RecurrenceJSON, item.Recurrence)
				expRev := firstPositiveInt64(item.ExpectedRevision, item.Revision)
				op := strings.ToLower(strings.TrimSpace(item.Op))
				if op == "" {
					if itemID != "" {
						op = "update"
					} else {
						op = "create"
					}
				}
				switch op {
				case "create":
					title := ""
					if item.Title != nil {
						title = *item.Title
					}
					allDay := item.AllDay != nil && *item.AllDay
					est := 0
					if item.EstimatedMinutes != nil {
						est = *item.EstimatedMinutes
					}
					link, linkedDue, linkedTask, attachedPage, note, movedNote, unschReason := "", "", "", "", body.Note, "", ""
					if item.Link != nil {
						link = *item.Link
					}
					if item.LinkedDueID != nil {
						linkedDue = *item.LinkedDueID
					}
					if item.LinkedTaskID != nil {
						linkedTask = *item.LinkedTaskID
					}
					if item.AttachedPageID != nil {
						attachedPage = *item.AttachedPageID
					}
					if item.Note != nil {
						note = *item.Note
					}
					if item.MovedNote != nil {
						movedNote = *item.MovedNote
					}
					if item.UnscheduledReason != nil {
						unschReason = *item.UnscheduledReason
					}
					res, err := database.CreateCalendarEvent(ctx, userID, db.CreateCalendarEventInput{
						ID: itemID, Kind: item.Kind, Title: title, StartAt: item.StartAt, EndAt: item.EndAt,
						DueAt: item.DueAt, AllDay: allDay, RecurrenceJSON: recJSON,
						Link: link, SourceSite: item.SourceSite, SourceID: item.SourceID,
						LinkedDueID: linkedDue, LinkedTaskID: linkedTask, AttachedPageID: attachedPage,
						EstimatedMinutes: est, Note: note, MovedNote: movedNote, UnscheduledReason: unschReason,
						ActorKind: actorKind, ActorBotID: actorBotID, JobID: jobID,
					})
					if err != nil {
						return err
					}
					results = append(results, res)
				case "update":
					res, err := database.UpdateCalendarEvent(ctx, userID, itemID, db.UpdateCalendarEventInput{
						Title: item.Title, StartAt: item.StartAt, EndAt: item.EndAt, DueAt: item.DueAt, AllDay: item.AllDay,
						RecurrenceJSON: recJSON, Link: item.Link, LinkedDueID: item.LinkedDueID,
						LinkedTaskID: item.LinkedTaskID, AttachedPageID: item.AttachedPageID,
						EstimatedMinutes: item.EstimatedMinutes, Done: item.Done, Note: item.Note,
						MovedNote: item.MovedNote, UnscheduledReason: item.UnscheduledReason,
						ExpectedRevision: expRev, ActorKind: actorKind, ActorBotID: actorBotID, JobID: jobID,
					})
					if err != nil {
						return err
					}
					results = append(results, res)
				case "trash":
					res, err := database.TrashCalendarEvent(ctx, userID, itemID, actorKind, actorBotID, jobID, expRev)
					if err != nil {
						return err
					}
					results = append(results, res)
				case "restore":
					res, err := database.RestoreCalendarEvent(ctx, userID, itemID, actorKind, actorBotID, jobID)
					if err != nil {
						return err
					}
					results = append(results, res)
				default:
					return db.ErrOwnerSyncInvalid
				}
			}
			return nil
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	}
}
