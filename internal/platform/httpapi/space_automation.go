package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxWebhookBodyBytes = 1 << 20 // 1 MiB

func writeAutomationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrScheduleAttemptNotRunning):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "schedule_attempt_not_running", "message": "This attempt is no longer running."})
	case errors.Is(err, db.ErrScheduleChanged):
		writeJSON(w, http.StatusPreconditionFailed, map[string]string{"code": "schedule_changed", "message": "This schedule changed. Review the latest version and try again."})
	case errors.Is(err, db.ErrScheduleInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_schedule", "message": "Invalid schedule expression."})
	case errors.Is(err, db.ErrWebhookNotFound), errors.Is(err, db.ErrWorkflowRunNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrWebhookDisabled):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "webhook_disabled"})
	case errors.Is(err, db.ErrWebhookSignature):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_signature"})
	case errors.Is(err, db.ErrWorkflowApprovalState):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_waiting_approval"})
	default:
		writeSpaceError(w, err)
	}
}

func (s *SpacesService) SpaceSchedules() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			list, err := s.database.ListSpaceSchedules(r.Context(), userID, spaceID)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"schedules": list})
		case http.MethodPost:
			var in db.SpaceScheduleInput
			if decodeJSON(w, r, &in) != nil {
				return
			}
			in.ID = ""
			saved, err := s.database.UpsertSpaceSchedule(r.Context(), userID, spaceID, in)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, saved)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

// Accept exactly one strong config tag. An omitted header supports old clients,
// but an empty, malformed, weak or wildcard tag must never disable a check.
func scheduleIfMatch(w http.ResponseWriter, r *http.Request) (string, bool) {
	tags := r.Header.Values("If-Match")
	if len(tags) == 0 {
		return "", true
	}
	tag := strings.TrimSpace(tags[0])
	if len(tags) == 1 && len(tag) == 66 && tag[0] == '"' && tag[65] == '"' {
		if _, err := hex.DecodeString(tag[1:65]); err == nil {
			return tag[1:65], true
		}
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_schedule_version"})
	return "", false
}

func (s *SpacesService) SpaceScheduleItem() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		scheduleID := chi.URLParam(r, "scheduleID")
		ifVersion, ok := scheduleIfMatch(w, r)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodPatch:
			var in db.SpaceScheduleInput
			if decodeJSON(w, r, &in) != nil {
				return
			}
			in.ID = scheduleID
			in.IfVersion = ifVersion
			saved, err := s.database.UpsertSpaceSchedule(r.Context(), userID, spaceID, in)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, saved)
		case http.MethodDelete:
			if err := s.database.DeleteSpaceScheduleIfCurrent(r.Context(), userID, spaceID, scheduleID, ifVersion); err != nil {
				writeAutomationError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

var scheduleAttemptID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Leave legacy requests unchanged. A cursor is only valid with a fixed
// page size. Exact lookups cannot also supply a cursor or another selector.
func scheduleHistoryQuery(w http.ResponseWriter, r *http.Request, version string) (before, attempt string, ok bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	valid := err == nil
	for key, values := range q {
		switch key {
		case "before", "attempt":
			valid = valid && len(values) == 1 && scheduleAttemptID.MatchString(values[0])
		case "limit":
			valid = valid && len(values) == 1 && values[0] == "100"
		default:
			valid = false
		}
	}
	if !valid || !(q.Has("limit") && !q.Has("attempt") || q.Has("attempt") && len(q) == 1) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_schedule_history_query"})
		return "", "", false
	}
	if version == "" {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"code": "schedule_version_required"})
		return "", "", false
	}
	return q.Get("before"), q.Get("attempt"), true
}

func (s *SpacesService) SpaceScheduleHistory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		version, ok := scheduleIfMatch(w, r)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if r.URL.RawQuery != "" {
			before, attempt, ok := scheduleHistoryQuery(w, r, version)
			if !ok {
				return
			}
			page, err := s.database.SpaceScheduleHistoryPage(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "scheduleID"), version, before, attempt)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, page)
			return
		}
		runs, err := s.database.SpaceScheduleHistory(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "scheduleID"), version)
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
	}
}

func (s *SpacesService) SpaceScheduleCancelRun() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		version, ok := scheduleCancelVersion(w, r)
		if !ok {
			return
		}
		attempt, err := s.database.CancelSpaceScheduleAttempt(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "scheduleID"), chi.URLParam(r, "attemptID"), version)
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, attempt)
	}
}

// This new action always requires the exact configuration the person reviewed.
// Ownership and attempt identity never come from a request body.
func scheduleCancelVersion(w http.ResponseWriter, r *http.Request) (string, bool) {
	version, ok := scheduleIfMatch(w, r)
	if !ok {
		return "", false
	}
	if version == "" {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"code": "schedule_version_required"})
		return "", false
	}
	if r.ContentLength != 0 {
		var input *struct{}
		if decodeJSONUpTo(w, r, &input, 1024) != nil {
			return "", false
		}
		if input == nil {
			rejectInvalidJSON(w)
			return "", false
		}
	}
	return version, true
}

func (s *SpacesService) SpaceScheduleRunNow() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		ifVersion, ok := scheduleIfMatch(w, r)
		if !ok {
			return
		}
		threadID, err := s.database.RunSpaceScheduleNowIfCurrent(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "scheduleID"), ifVersion)
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread_id": threadID})
	}
}

func (s *SpacesService) SpaceWebhooks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			list, err := s.database.ListSpaceWebhooks(r.Context(), userID, spaceID)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"webhooks": list})
		case http.MethodPost:
			var in db.SpaceWebhookInput
			if decodeJSON(w, r, &in) != nil {
				return
			}
			saved, err := s.database.UpsertSpaceWebhook(r.Context(), userID, spaceID, in)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, saved)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SpaceWebhookItem() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		webhookID := chi.URLParam(r, "webhookID")
		switch r.Method {
		case http.MethodPatch:
			var in db.SpaceWebhookInput
			if decodeJSON(w, r, &in) != nil {
				return
			}
			in.ID = webhookID
			saved, err := s.database.UpsertSpaceWebhook(r.Context(), userID, spaceID, in)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, saved)
		case http.MethodDelete:
			if err := s.database.DeleteSpaceWebhook(r.Context(), userID, spaceID, webhookID); err != nil {
				writeAutomationError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

// InboundWebhook handles public HMAC-verified webhook triggers so webhooks run with Misty Desktop closed.
func InboundWebhook(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		webhookID := strings.TrimSpace(chi.URLParam(r, "webhookID"))
		if webhookID == "" {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes+1))
		if err != nil || len(rawBody) > maxWebhookBodyBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "payload_too_large"})
			return
		}
		signature := r.Header.Get("X-Hub-Signature-256")
		if signature == "" {
			signature = r.Header.Get("X-Misty-Signature-256")
		}
		eventType := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
		if eventType == "" {
			eventType = strings.TrimSpace(r.Header.Get("X-Misty-Event"))
		}
		if eventType == "" {
			eventType = "webhook"
		}
		branch := extractWebhookBranch(rawBody)
		threadID, triggered, err := database.TriggerSpaceWebhook(r.Context(), webhookID, eventType, branch, signature, rawBody)
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		if !triggered {
			writeJSON(w, http.StatusOK, map[string]any{"triggered": false})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"triggered": true, "thread_id": threadID})
	}
}

func extractWebhookBranch(rawBody []byte) string {
	var parsed map[string]any
	if json.Unmarshal(rawBody, &parsed) != nil {
		return ""
	}
	if b, ok := parsed["branch"].(string); ok && strings.TrimSpace(b) != "" {
		return strings.TrimSpace(b)
	}
	if ref, ok := parsed["ref"].(string); ok && strings.TrimSpace(ref) != "" {
		return strings.TrimPrefix(strings.TrimSpace(ref), "refs/heads/")
	}
	if pr, ok := parsed["pull_request"].(map[string]any); ok {
		if base, ok := pr["base"].(map[string]any); ok {
			if ref, ok := base["ref"].(string); ok {
				return strings.TrimSpace(ref)
			}
		}
	}
	return ""
}

func (s *SpacesService) SpaceWorkflowRuns() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			page, err := s.database.SpaceWorkflowHistoryForThread(r.Context(), userID, spaceID, r.URL.Query().Get("before"), r.URL.Query().Get("thread_id"))
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, page)
		case http.MethodPost:
			var in db.SpaceWorkflowRunInput
			if decodeJSON(w, r, &in) != nil {
				return
			}
			in.IdempotencyKey = r.Header.Get("Idempotency-Key")
			run, err := s.database.StartSpaceWorkflowRun(r.Context(), userID, spaceID, in)
			if err != nil {
				writeAutomationError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, run)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SpaceWorkflowRunApprove() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Approved *bool  `json:"approved"`
			StepID   string `json:"step_id"`
			ThreadID string `json:"thread_id,omitempty"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.Approved == nil {
			writeAutomationError(w, db.ErrSpaceInvalid)
			return
		}
		run, err := s.database.RespondSpaceWorkflowStep(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "runID"), *body.Approved, body.StepID, body.ThreadID)
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, run)
	}
}

func (s *SpacesService) SpaceWorkflowRunCancel() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		run, err := s.database.CancelSpaceWorkflowRun(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "runID"))
		if err != nil {
			writeAutomationError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, run)
	}
}
