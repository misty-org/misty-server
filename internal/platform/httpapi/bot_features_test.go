package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func TestRunPassForbiddenRoutesBlocked(t *testing.T) {
	forbidden := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/me/account"},
		{http.MethodPost, "/v1/me/password"},
		{http.MethodPost, "/v1/auth/second-factor/verify"},
		{http.MethodGet, "/v1/me/2fa"},
		{http.MethodGet, "/v1/me/devices"},
		{http.MethodDelete, "/v1/me/devices/dev_1"},
		{http.MethodGet, "/v1/me/sessions"},
		{http.MethodDelete, "/v1/spaces/spc_123"},
		{http.MethodPost, "/v1/me/purge"},
		{http.MethodDelete, "/v1/me/memory/mf_1/permanent"},
		{http.MethodPost, "/v1/spaces/spc_123/messages"},
		{http.MethodPost, "/v1/spaces/spc_123/conversations/conv_1/messages"},
		{http.MethodPost, "/v1/me/bots/bot_1/mentions/men_1/publish"},
		{http.MethodPost, "/v1/me/memory/mf_1/publish"},
		{http.MethodPut, "/v1/me/memory/mf_1/public"},
		{http.MethodPost, "/v1/me/pages/page_1/add-to-library"},
		{http.MethodPost, "/v1/me/bot-questions/q_1/answer"},
		{http.MethodPut, "/v1/me/bots"},
		{http.MethodPost, "/v1/me/bot-jobs/job_1/run-passes"},
		{http.MethodPost, "/v1/me/calendar/changes/c_1/accept"},
		{http.MethodPost, "/v1/me/calendar/changes/c_1/undo"},
		{http.MethodPost, "/v1/me/automations/a_1/approve"},
		{http.MethodPost, "/v1/me/automations/a_1/approve-script"},
		{http.MethodPut, "/v1/spaces/spc_123/messages/msg_1"},
		{http.MethodPut, "/v1/spaces/spc_123/conversations/conv_1/messages/msg_1"},
		{http.MethodPatch, "/v1/spaces/spc_123/messages/msg_1"},
		{http.MethodPost, "/v1/spaces/spc_123/tasks/tsk_1/comments"},
		{http.MethodPatch, "/v1/spaces/spc_123/task-comments/cmt_1"},
		{http.MethodPost, "/v1/space-invitations/tok_abc"},
		{http.MethodPut, "/v1/spaces/spc_123/messages/msg_1/reactions/wave"},
		{http.MethodPatch, "/v1/spaces/spc_123"},
		{http.MethodPost, "/v1/spaces/spc_123/conversations"},
		{http.MethodGet, "/v1/me/blocked"},
		{http.MethodPut, "/v1/me/status"},
		{http.MethodPut, "/V1/me/bots/"},
		{http.MethodPost, "/API/V1/spaces//spc_123/messages/../messages/"},
	}
	for _, tc := range forbidden {
		if !IsForbiddenForRunPass(tc.method, tc.path) {
			t.Errorf("IsForbiddenForRunPass(%s, %s) = false, want true", tc.method, tc.path)
		}
	}

	if got := extractSpaceIDFromPath("/V1/spaces/Spc_MixedCase_123/tasks/"); got != "Spc_MixedCase_123" {
		t.Errorf("extractSpaceIDFromPath preserved case = %q, want Spc_MixedCase_123", got)
	}

	allowed := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/me/bots"},
		{http.MethodGet, "/v1/me/pages"},
		{http.MethodPost, "/v1/me/pages"},
		{http.MethodGet, "/v1/me/calendar/events"},
		{http.MethodPost, "/v1/me/calendar/events"},
		{http.MethodPatch, "/v1/me/bot-jobs/job_1/progress"},
		{http.MethodPost, "/v1/me/bot-exchanges"},
		{http.MethodPost, "/v1/me/bot-groups/grp_1/messages"},
		{http.MethodGet, "/v1/spaces/spc_123/tasks"},
		{http.MethodPost, "/v1/spaces/spc_123/tasks"},
	}
	for _, tc := range allowed {
		if IsForbiddenForRunPass(tc.method, tc.path) {
			t.Errorf("IsForbiddenForRunPass(%s, %s) = true, want false", tc.method, tc.path)
		}
	}

	// Verify human-only HTTP handlers reject RunPassContext with 403 run_pass_forbidden.
	rp := &RunPassContext{
		OwnerUserID:     "usr_1",
		BotID:           "bot_1",
		JobID:           "job_1",
		DeviceID:        "dev_1",
		Capabilities:    []string{"pages.write", "calendar.write"},
		AllowedSpaceIDs: []string{"spc_allowed"},
	}
	if !RunPassAllowsSpace(rp, "spc_allowed") || RunPassAllowsSpace(rp, "spc_other") {
		t.Error("RunPassAllowsSpace failed space boundary check")
	}
	if !HasRunPassCapability(rp, "pages.write") || HasRunPassCapability(rp, "admin") {
		t.Error("HasRunPassCapability failed capability check")
	}

	handlers := map[string]http.HandlerFunc{
		"PublishOwnerPageToLibrary": PublishOwnerPageToLibrary(&db.Database{}, NewMemoryLibraryObjectStore()),
		"PutOwnerBot":               PutOwnerBot(&db.Database{}),
		"AnswerBotQuestion":         AnswerBotQuestion(&db.Database{}),
		"AcceptCalendarSuggestion":  AcceptCalendarSuggestion(&db.Database{}),
		"DeclineCalendarSuggestion": DeclineCalendarSuggestion(&db.Database{}),
		"UndoCalendarChange":        UndoCalendarChange(&db.Database{}),
		"ApproveAutomationScript":   ApproveAutomationScript(&db.Database{}),
		"IssueBotRunPass":           IssueBotRunPass(&db.Database{}),
		"StopBotJob":                StopBotJob(&db.Database{}),
		"CreateBotGroup":            CreateBotGroup(&db.Database{}),
	}
	for name, h := range handlers {
		req := httptest.NewRequest(http.MethodPost, "http://example.test/v1/test", strings.NewReader(`{}`))
		req = req.WithContext(WithRunPassContext(req.Context(), rp))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"run_pass_forbidden"`) {
			t.Errorf("%s with run pass = %d (%s), want 403 run_pass_forbidden", name, rec.Code, rec.Body.String())
		}
	}
}

func TestCalendarShortfallsAndReschedulePolicy(t *testing.T) {
	settings := db.CalendarSettings{
		OwnerUserID: "usr_1",
		Timezone:    "UTC",
		UsableHours: []db.UsableHoursWindow{
			{Day: 1, Start: "09:00", End: "12:00"},
			{Day: 2, Start: "09:00", End: "12:00"},
		},
		MaxSessionMinutes:     90,
		ReminderMinutesBefore: 15,
	}
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	dueAt := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) // Only 120 free min left today
	s1, e1 := now.Add(-60*time.Minute), now                 // 60m already planned (missed)
	events := []db.CalendarEvent{
		{ID: "due_1", Kind: "due_item", Title: "Essay", DueAt: &dueAt, EstimatedMinutes: 240},
		{ID: "ws_1", Kind: "work_session", Title: "Outline", LinkedDueID: "due_1", StartAt: &s1, EndAt: &e1, CreatedByKind: "bot", CreatedByBotID: "bot_1"},
	}
	shortfalls := db.CalculateShortfalls(now, settings, events)
	if len(shortfalls) != 1 || shortfalls[0].ShortfallMinutes != 60 || shortfalls[0].Fits {
		t.Fatalf("unexpected shortfall: %+v", shortfalls)
	}
	dec := db.PlanMissedSessionReschedule(now, settings, events[1], &dueAt, nil)
	if dec.Action != "move" || dec.NewStart == nil || !dec.NewStart.Equal(now) {
		t.Fatalf("unexpected reschedule decision: %+v", dec)
	}
}

func TestAutomationGuardsAndScriptSigning(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jkt := security.Thumbprint(&key.PublicKey)
	sha, _, err := db.ComputeAutomationScriptSHA256("curl -s https://example.com", json.RawMessage(`["web.fetch"]`))
	if err != nil {
		t.Fatal(err)
	}
	scriptPayload := db.CanonicalAutomationScriptPayload(sha)
	if string(scriptPayload) != `{"script_sha256":"`+sha+`"}` {
		t.Fatalf("unexpected canonical automation script payload: %s", string(scriptPayload))
	}
	sig, err := security.SignRecord(key, security.DomainAutomationScript, scriptPayload, 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := security.VerifySignedRecord(sig, security.DomainAutomationScript, scriptPayload, jkt); err != nil {
		t.Fatalf("valid script approval signature rejected: %v", err)
	}
	// Mutated script changes SHA and fails signature check.
	shaTampered, _, _ := db.ComputeAutomationScriptSHA256("rm -rf /", json.RawMessage(`["web.fetch"]`))
	if _, err := security.VerifySignedRecord(sig, security.DomainAutomationScript, db.CanonicalAutomationScriptPayload(shaTampered), jkt); err == nil {
		t.Fatal("tampered script must fail signature verification")
	}

	// Single-claim guard + 5-failure auto-disable.
	sched := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	if err := db.EvaluateAutomationClaim("dev_1", "dev_1", true, &sched, sched); !errors.Is(err, db.ErrAutomationAlreadyClaimed) {
		t.Fatalf("duplicate claim = %v, want ErrAutomationAlreadyClaimed", err)
	}
	if n, disabled := db.NextAutomationFailureState(4, "failed"); n != 5 || !disabled {
		t.Fatalf("5th failure = (%d, %v), want (5, true)", n, disabled)
	}
}

func TestBotDelegationCardSigningAndOfflineBranch(t *testing.T) {
	// Depth-1 delegation guard.
	if err := db.ValidateDelegationDepth("delegate", "bjob_root"); !errors.Is(err, db.ErrBotDelegationDepth) {
		t.Fatalf("nested delegation = %v, want ErrBotDelegationDepth", err)
	}
	// Approval answer canonical payload signing.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jkt := security.Thumbprint(&key.PublicKey)
	payload := db.CanonicalApprovalAnswerPayload("bask_123", "allowed_once")
	if string(payload) != `{"decision":"allowed_once","question_id":"bask_123"}` {
		t.Fatalf("unexpected canonical approval payload: %s", string(payload))
	}
	sig, err := security.SignRecord(key, security.DomainApprovalAnswer, payload, 1, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := security.VerifySignedRecord(sig, security.DomainApprovalAnswer, payload, jkt); err != nil {
		t.Fatalf("approval answer verification failed: %v", err)
	}
	cardPayload, err := db.CanonicalBotCardPayload("bot_1", []byte(`{"z":1,"a":{"d":"x&y","b":2}}`), 2)
	if err != nil {
		t.Fatal(err)
	}
	wantCard := `{"bot_id":"bot_1","card":{"a":{"b":2,"d":"x&y"},"z":1},"card_version":2}`
	if string(cardPayload) != wantCard {
		t.Fatalf("CanonicalBotCardPayload = %s, want %s", string(cardPayload), wantCard)
	}
	wantConfirm := `{"background_jkt":"bg","confirmation_id":"dc_1","target_device_id":"dev_1","user_present_jkt":"up"}`
	if got := string(db.DeviceConfirmSignPayload("dc_1", "dev_1", "up", "bg")); got != wantConfirm {
		t.Fatalf("DeviceConfirmSignPayload = %s, want %s", got, wantConfirm)
	}
	if got := string(db.DeviceRevokeSignPayload("dev_1")); got != `{"target_device_id":"dev_1"}` {
		t.Fatalf("DeviceRevokeSignPayload = %s", got)
	}
	// Offline branch divergence detection.
	if !db.DetectParentDivergence(map[string]string{"t1": "t2_laptop"}, "t1", "t2_desktop") {
		t.Fatal("expected offline branch divergence")
	}
	if got := db.OfflineForkTitle("Studio Desktop"); got != "Continued offline on Studio Desktop" {
		t.Fatalf("OfflineForkTitle = %q", got)
	}
}
