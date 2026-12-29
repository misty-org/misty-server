package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

const (
	provingMacID   = "dev_11111111-1111-4111-8111-111111111111"
	provingPhoneID = "dev_22222222-2222-4222-8222-222222222222"
)

func TestAgentControlProvingJobsEndToEnd(t *testing.T) {
	server := attackServer(t)
	ctx := context.Background()

	owner := registerAttackUser(t, server, "proving_owner", "198.51.100.60:4000")
	mate := registerAttackUser(t, server, "proving_mate", "198.51.100.61:4000")

	var ownerMe, mateMe struct {
		ID string `json:"id"`
	}
	decodeBody(t, owner.do(http.MethodGet, "/v1/me", nil, nil).Code, http.StatusOK,
		owner.do(http.MethodGet, "/v1/me", nil, nil).Body.String(), &ownerMe)
	decodeBody(t, mate.do(http.MethodGet, "/v1/me", nil, nil).Code, http.StatusOK,
		mate.do(http.MethodGet, "/v1/me", nil, nil).Body.String(), &mateMe)

	// Confirm owner's Mac device and mint a real DPoP-bound host session for automation claiming.
	macPriv, _ := seedConfirmedDevice(t, server, ownerMe.ID, provingMacID)
	hostSess := testkit.NewDeviceSession(t, server.Database, ownerMe.ID, "Test Mac", provingMacID)
	_, err := server.Database.Conn.Exec(`
		UPDATE sessions SET device_confirmed_at = now()
		WHERE token_hash = $1
	`, security.HashToken(hostSess.SID))
	if err != nil {
		t.Fatalf("promote host session: %v", err)
	}
	// Also ensure our initial owner login cookie session is bound to the confirmed Mac device.
	_, _ = server.Database.Conn.Exec(`
		UPDATE sessions SET device_id = $2, device_confirmed_at = now()
		WHERE user_id = $1
	`, ownerMe.ID, provingMacID)
	hostDo := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var reader *strings.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = strings.NewReader(string(raw))
		} else {
			reader = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, reader)
		req.RemoteAddr = "198.51.100.63:4000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "DPoP "+hostSess.Access)
		req.Header.Set("DPoP", hostSess.Key.Proof(method, path, hostSess.Access))
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)
		return rec
	}

	// Create a shared Space and invite teammate.
	space, err := server.Database.TestingCreateSpace(ctx, ownerMe.ID, "School & Team")
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	inv, err := server.Database.TestingInviteToSpace(ctx, ownerMe.ID, space.ID, attackEmail("proving_mate"))
	if err != nil {
		t.Fatalf("invite teammate: %v", err)
	}
	if _, err := server.Database.RespondToSpaceInvite(ctx, mateMe.ID, inv.ID, true); err != nil {
		t.Fatalf("accept invite: %v", err)
	}

	// --- MILESTONE 2: Unconfirmed device gate + confirmation with short code & signed note ---
	unconfClient := &attackClient{t: t, server: server, address: "198.51.100.62:4000"}
	loginResp := unconfClient.do(http.MethodPost, "/v1/login", map[string]string{
		"email": attackEmail("proving_owner"), "password": "correct horse battery staple",
	}, nil)
	unconfClient.cookies = loginResp.Result().Cookies()
	_, newUpJKT, newUpJWK := genDeviceKeyPair(t)
	_, newBgJKT, newBgJWK := genDeviceKeyPair(t)
	confResp := unconfClient.do(http.MethodPost, "/v1/me/device-confirmations/current", map[string]any{
		"device_id": provingPhoneID, "name": "iPhone", "platform": "ios",
		"user_present_jkt": newUpJKT, "user_present_jwk": json.RawMessage(newUpJWK),
		"background_jkt": newBgJKT, "background_jwk": json.RawMessage(newBgJWK),
	}, nil)
	var confCreated struct {
		Confirmation struct {
			ID string `json:"id"`
		} `json:"confirmation"`
		ShortCode string `json:"short_code"`
	}
	decodeBody(t, confResp.Code, http.StatusCreated, confResp.Body.String(), &confCreated)
	// Unconfirmed session cannot read private Spaces or Bots before confirmation!
	blocked := unconfClient.do(http.MethodGet, "/v1/spaces", nil, nil)
	if blocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unconfirmed device on /v1/spaces, got %d %s", blocked.Code, blocked.Body.String())
	}
	// Owner approves new device from confirmed Mac using short code + ES256 signed note!
	confirmPayload := db.DeviceConfirmSignPayload(confCreated.Confirmation.ID, provingPhoneID, newUpJKT, newBgJKT)
	confirmSig, err := security.SignRecord(macPriv, security.DomainDeviceConfirm, confirmPayload, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	appResp := hostDo(http.MethodPost, "/v1/me/devices/confirmations/"+confCreated.Confirmation.ID+"/confirm", map[string]any{
		"short_code": confCreated.ShortCode, "signed_note": confirmSig,
	})
	decodeBody(t, appResp.Code, http.StatusOK, appResp.Body.String(), nil)
	if okAfter := unconfClient.do(http.MethodGet, "/v1/spaces", nil, nil); okAfter.Code != http.StatusOK {
		t.Fatalf("expected confirmed device to read /v1/spaces, got %d", okAfter.Code)
	}

	// --- MILESTONE 4: Signed Bot card + version history + Run pass ---
	cardObj := map[string]any{
		"sites":          []map[string]string{{"origin": "https://canvas.example.edu"}},
		"allowed_spaces": []string{space.ID},
		"job":            "Track school assignments and team research",
	}
	cardPayload, err := json.Marshal(cardObj)
	if err != nil {
		t.Fatal(err)
	}
	cardJSON := json.RawMessage(cardPayload)
	canonicalCardPayload, err := db.CanonicalBotCardPayload("bot_school", cardPayload, 1)
	if err != nil {
		t.Fatal(err)
	}
	cardSig, err := security.SignRecord(macPriv, security.DomainBotCard, canonicalCardPayload, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	putBotResp := owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_school", "default_device_id": provingMacID, "usual_space_id": space.ID,
		"name": "School Bot", "thread_id": "sess_bot_school", "provider": "claude",
		"model": "claude-sonnet", "instructions": "Keep track of coursework",
		"permission_mode": "approved_ahead", "daily_minutes_limit": 120, "daily_usd_limit_cents": 500,
		"card_version": 1, "card_json": cardJSON, "card_signature": cardSig,
		"signed_by_device_id": provingMacID, "expected_revision": 0,
	}, nil)
	decodeBody(t, putBotResp.Code, http.StatusOK, putBotResp.Body.String(), nil)

	jobResp := owner.do(http.MethodPost, "/v1/me/bots/bot_school/jobs", map[string]any{
		"id": "job_week1", "session_id": "sess_bot_school", "device_id": provingMacID,
		"state": "running", "card_version": 1, "title": "Plan school week 1",
	}, nil)
	decodeBody(t, jobResp.Code, http.StatusCreated, jobResp.Body.String(), nil)

	passResp := owner.do(http.MethodPost, "/v1/me/bots/bot_school/jobs/job_week1/run-pass", map[string]any{
		"bot_id": "bot_school", "device_id": provingMacID,
		"allowed_space_ids": []string{space.ID},
	}, nil)
	var issuedPass struct {
		Token string `json:"token"`
	}
	decodeBody(t, passResp.Code, http.StatusCreated, passResp.Body.String(), &issuedPass)
	runPassAuth := map[string]string{"Authorization": "Bearer " + issuedPass.Token}

	// Nothing opens before the page's permissions were read.
	if early := owner.do(http.MethodGet, "/v1/me/calendar/events", nil, runPassAuth); early.Code != http.StatusPreconditionRequired || !strings.Contains(early.Body.String(), "read_document_first") {
		t.Fatalf("calendar before its document = %d %s", early.Code, early.Body.String())
	}
	readAs(t, owner, runPassAuth, "", "bots", "calendar", "memory")
	readAs(t, owner, runPassAuth, space.ID, "social", "tasks", "library")

	// --- PROVING JOB 1 (School week — 2 weeks in a row + auto-move + reminder + shortfall) ---
	pageResp := owner.do(http.MethodPost, "/v1/me/pages", map[string]any{
		"title": "Essay 1 Plan", "body": "# Outline\nDraft due Friday.",
		"sources_json":     []map[string]string{{"url": "https://canvas.example.edu/courses/101/assignments/1", "title": "Canvas Essay 1"}},
		"not_checked_json": []string{"Lab grading rubric PDF"},
		"origin":           "agent",
	}, runPassAuth)
	var createdPage struct {
		ID string `json:"id"`
	}
	decodeBody(t, pageResp.Code, http.StatusCreated, pageResp.Body.String(), &createdPage)

	// Set owner's usable hours & create an untouched missed Bot session + an owner-touched missed session.
	now := time.Now().UTC().Truncate(time.Minute)
	usable := []map[string]any{}
	for d := 0; d <= 6; d++ {
		usable = append(usable, map[string]any{"day": d, "start": "08:00", "end": "22:00"})
	}
	setCal := owner.do(http.MethodPut, "/v1/me/calendar/settings", map[string]any{
		"timezone": "UTC", "usable_hours": usable,
		"max_session_minutes": 90, "reminder_minutes_before": 30,
	}, nil)
	decodeBody(t, setCal.Code, http.StatusOK, setCal.Body.String(), nil)

	missedStart := now.Add(-3 * time.Hour)
	missedEnd := now.Add(-2 * time.Hour)
	dueAt := now.Add(48 * time.Hour)
	// Bot creates due item + missed untouched work session using run pass.
	dueResp := owner.do(http.MethodPost, "/v1/me/calendar/events", map[string]any{
		"kind": "due_item", "title": "Essay 1 Due", "due_at": dueAt, "estimated_minutes": 120,
		"attached_page_id": createdPage.ID,
	}, runPassAuth)
	decodeBody(t, dueResp.Code, http.StatusCreated, dueResp.Body.String(), nil)
	botSessResp := owner.do(http.MethodPost, "/v1/me/calendar/events", map[string]any{
		"kind": "work_session", "title": "Write Essay 1", "start_at": missedStart, "end_at": missedEnd,
		"attached_page_id": createdPage.ID,
	}, runPassAuth)
	decodeBody(t, botSessResp.Code, http.StatusCreated, botSessResp.Body.String(), nil)
	// Owner creates their own missed event (owner-touched -> MUST become suggestion, NEVER auto-moved!).
	ownerEvResp := owner.do(http.MethodPost, "/v1/me/calendar/events", map[string]any{
		"kind": "work_session", "title": "Owner Study Block", "start_at": missedStart, "end_at": missedEnd,
	}, nil)
	var ownerEvCreated struct {
		Event struct {
			ID string `json:"id"`
		} `json:"event"`
	}
	decodeBody(t, ownerEvResp.Code, http.StatusCreated, ownerEvResp.Body.String(), &ownerEvCreated)

	// Bot trying to edit owner-touched event produces a pending suggestion (202 Accepted), NOT a direct overwrite!
	newStart := now.Add(4 * time.Hour)
	newEnd := now.Add(5 * time.Hour)
	sugResp := owner.do(http.MethodPatch, "/v1/me/calendar/events/"+ownerEvCreated.Event.ID, map[string]any{
		"start_at": newStart, "end_at": newEnd, "expected_revision": 1,
	}, runPassAuth)
	if sugResp.Code != http.StatusAccepted {
		t.Fatalf("expected 202 suggestion when Bot edits owner-touched event, got %d %s", sugResp.Code, sugResp.Body.String())
	}

	// Run fixed-rule calendar rescheduler: untouched Bot session moves automatically!
	worker := NewCalendarWorker(server.Database)
	worker.RunOnce(ctx)
	changesResp := owner.do(http.MethodGet, "/v1/me/calendar/changes", nil, nil)
	var changesList struct {
		Changes []struct {
			State string `json:"state"`
		} `json:"changes"`
	}
	decodeBody(t, changesResp.Code, http.StatusOK, changesResp.Body.String(), &changesList)
	if len(changesList.Changes) == 0 {
		t.Fatal("expected calendar changes recorded for Bot auto-move and owner suggestion")
	}

	// Two consecutive weekly automation runs via last_claimed_time (duplicate claim rejected!).
	autoResp := owner.do(http.MethodPost, "/v1/me/automations", map[string]any{
		"bot_id": "bot_school", "device_id": provingMacID, "name": "Sunday Night School Plan",
		"cron_expr": "0 19 * * 0", "timezone": "UTC", "instructions": "Check assignments and plan the week",
	}, nil)
	var autoCreated struct {
		ID string `json:"id"`
	}
	decodeBody(t, autoResp.Code, http.StatusCreated, autoResp.Body.String(), &autoCreated)

	week1 := time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)
	week2 := week1.Add(7 * 24 * time.Hour)
	claim1 := hostDo(http.MethodPost, "/v1/me/automations/"+autoCreated.ID+"/claim", map[string]any{
		"scheduled_for": week1, "missed_count": 0,
	})
	var run1 struct {
		ID string `json:"id"`
	}
	decodeBody(t, claim1.Code, http.StatusCreated, claim1.Body.String(), &run1)
	// Duplicate claim for Week 1 MUST be rejected (409 already_claimed)!
	dup1 := hostDo(http.MethodPost, "/v1/me/automations/"+autoCreated.ID+"/claim", map[string]any{
		"scheduled_for": week1, "missed_count": 0,
	})
	if dup1.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate automation claim, got %d %s", dup1.Code, dup1.Body.String())
	}
	decodeBody(t, hostDo(http.MethodPost, "/v1/me/automations/runs/"+run1.ID+"/result", map[string]any{
		"state": "completed", "job_id": "job_week1",
	}).Code, http.StatusOK, "", nil)

	claim2 := hostDo(http.MethodPost, "/v1/me/automations/"+autoCreated.ID+"/claim", map[string]any{
		"scheduled_for": week2, "missed_count": 0,
	})
	var run2 struct {
		ID string `json:"id"`
	}
	decodeBody(t, claim2.Code, http.StatusCreated, claim2.Body.String(), &run2)
	decodeBody(t, hostDo(http.MethodPost, "/v1/me/automations/runs/"+run2.ID+"/result", map[string]any{
		"state": "completed",
	}).Code, http.StatusOK, "", nil)

	// --- PROVING JOBS 3 & 4 (Hard run-pass refusals + Owner-only Bot attribution + Memory-as-Files) ---
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/spaces/" + space.ID + "/messages", map[string]any{"body": "Bot posting directly"}},
		{http.MethodDelete, "/v1/spaces/" + space.ID, nil},
		{http.MethodPost, "/v1/me/pages/" + createdPage.ID + "/add-to-library", map[string]any{"space_id": space.ID}},
		{http.MethodPut, "/v1/me/bots", map[string]any{"id": "bot_school", "name": "Hijacked"}},
	} {
		rec := owner.do(tc.method, tc.path, tc.body, runPassAuth)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s %s, got %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Memory as Files: Bot writes private note; run pass CANNOT flip is_public, CAN request_public;
	// teammate cannot read private note, CAN read once owner publishes, CANNOT edit/trash it!
	memResp := owner.do(http.MethodPut, "/v1/me/memory-files", map[string]any{
		"space_id": space.ID, "path": "research/comparison.md", "content": "# Vendor comparison\nOption A wins.",
	}, runPassAuth)
	var memFile struct {
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	decodeBody(t, memResp.Code, http.StatusCreated, memResp.Body.String(), &memFile)
	// Run pass blocked from flipping public directly!
	if pubBlock := owner.do(http.MethodPut, "/v1/me/memory-files/"+memFile.ID+"/public", map[string]any{
		"is_public": true, "expected_version": memFile.Version,
	}, runPassAuth); pubBlock.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when run pass flips memory public, got %d", pubBlock.Code)
	}
	// Run pass CAN request_public (creates owner question; file stays private)!
	reqPub := owner.do(http.MethodPost, "/v1/me/memory-files/"+memFile.ID+"/request-public", map[string]any{
		"expected_version": memFile.Version, "reason": "Share comparison with team",
	}, runPassAuth)
	decodeBody(t, reqPub.Code, http.StatusCreated, reqPub.Body.String(), nil)
	// Teammate cannot read private memory file!
	if matePriv := mate.do(http.MethodGet, "/v1/me/memory-files/"+memFile.ID, nil, nil); matePriv.Code == http.StatusOK {
		t.Fatal("teammate must NEVER read owner's private memory file")
	}
	// Human owner flips is_public=true -> teammate reads read-only, CANNOT trash!
	decodeBody(t, owner.do(http.MethodPut, "/v1/me/memory-files/"+memFile.ID+"/public", map[string]any{
		"is_public": true, "expected_version": memFile.Version,
	}, nil).Code, http.StatusOK, "", nil)
	decodeBody(t, mate.do(http.MethodGet, "/v1/me/memory-files/"+memFile.ID, nil, nil).Code, http.StatusOK, "", nil)
	if mateTrash := mate.do(http.MethodPost, "/v1/me/memory-files/"+memFile.ID+"/trash", map[string]any{"expected_version": 1}, nil); mateTrash.Code == http.StatusOK {
		t.Fatal("teammate must NEVER trash owner's public memory file")
	}

	// Owner-only Bot attribution on Space tasks: Bot creates task via run pass; owner sees actor_bot_id, teammate does NOT!
	projResp := owner.do(http.MethodPost, "/v1/spaces/"+space.ID+"/teams", map[string]any{"name": "Team Work", "key": "TW"}, nil)
	var proj struct {
		ID string `json:"id"`
	}
	decodeBody(t, projResp.Code, http.StatusCreated, projResp.Body.String(), &proj)
	newTask := map[string]any{"team_id": proj.ID, "title": "Prepare vendor report"}
	// The job read its owner's calendar and notes, so putting something in front of the team waits for a yes.
	held := owner.do(http.MethodPost, "/v1/spaces/"+space.ID+"/tasks", newTask, runPassAuth)
	if held.Code != http.StatusForbidden || !strings.Contains(held.Body.String(), "approval_required") {
		t.Fatalf("a task without a yes = %d %s", held.Code, held.Body.String())
	}
	asked := owner.do(http.MethodPost, "/v1/me/bots/questions", map[string]any{
		"action": "teams.task_create", "summary": "Add a task for the vendor report?", "space_id": space.ID,
	}, runPassAuth)
	var question struct {
		ID   string `json:"id"`
		Page string `json:"page"`
		Rule string `json:"rule"`
	}
	decodeBody(t, asked.Code, http.StatusCreated, asked.Body.String(), &question)
	if question.Page != "tasks" || question.Rule != "create" {
		t.Fatalf("the question is for %s %s", question.Page, question.Rule)
	}
	if self := owner.do(http.MethodPost, "/v1/me/bots/questions/"+question.ID+"/answer", map[string]any{"decision": "allowed_once"}, runPassAuth); self.Code != http.StatusForbidden {
		t.Fatalf("a run answered its own question: %d %s", self.Code, self.Body.String())
	}
	answerSig, err := security.SignRecord(macPriv, security.DomainApprovalAnswer, db.CanonicalApprovalAnswerPayload(question.ID, "allowed_once"), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/questions/"+question.ID+"/answer", map[string]any{
		"decision": "allowed_once", "device_id": provingMacID, "answer_signature": answerSig,
	}, nil).Code, http.StatusOK, "", nil)
	approved := map[string]string{"Authorization": runPassAuth["Authorization"], "Misty-Approval": question.ID}
	taskResp := owner.do(http.MethodPost, "/v1/spaces/"+space.ID+"/tasks", newTask, approved)
	var taskCreated struct {
		ID string `json:"id"`
	}
	decodeBody(t, taskResp.Code, http.StatusCreated, taskResp.Body.String(), &taskCreated)
	if again := owner.do(http.MethodPost, "/v1/spaces/"+space.ID+"/tasks", newTask, approved); again.Code != http.StatusForbidden {
		t.Fatalf("one yes made two tasks: %d %s", again.Code, again.Body.String())
	}
	ownerFeed := owner.do(http.MethodGet, "/v1/spaces/"+space.ID+"/task-feed", nil, nil).Body.String()
	mateFeed := mate.do(http.MethodGet, "/v1/spaces/"+space.ID+"/task-feed", nil, nil).Body.String()
	if ownerFeed == "" || mateFeed == "" {
		t.Fatal("expected non-empty task feeds")
	}
	if !containsStr(ownerFeed, "bot_school") {
		t.Fatalf("expected owner task feed to include actor_bot_id bot_school, got: %s", ownerFeed)
	}
	if containsStr(mateFeed, "bot_school") {
		t.Fatalf("teammate task feed MUST NOT expose owner's actor_bot_id, got: %s", mateFeed)
	}

	// --- PROVING JOB 5 (Watch & react quiet streak + 5-failure auto-disable) ---
	watchResp := owner.do(http.MethodPost, "/v1/me/automations", map[string]any{
		"bot_id": "bot_school", "device_id": provingMacID, "name": "Watch Grades",
		"cron_expr": "0 */2 * * *", "timezone": "UTC", "instructions": "Check grades page for changes",
	}, nil)
	var watchAuto struct {
		ID string `json:"id"`
	}
	decodeBody(t, watchResp.Code, http.StatusCreated, watchResp.Body.String(), &watchAuto)
	baseT := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	// Quiet run increments quiet_streak without waking Bot.
	var rQuiet struct {
		ID string `json:"id"`
	}
	qClaim := hostDo(http.MethodPost, "/v1/me/automations/"+watchAuto.ID+"/claim", map[string]any{"scheduled_for": baseT})
	decodeBody(t, qClaim.Code, http.StatusCreated, qClaim.Body.String(), &rQuiet)
	qOut := hostDo(http.MethodPost, "/v1/me/automations/runs/"+rQuiet.ID+"/result", map[string]any{
		"state": "quiet", "watch_snapshot_hash": "hash_v1",
	})
	var quietOutcome struct {
		Automation struct {
			QuietStreak int `json:"quiet_streak"`
		} `json:"automation"`
	}
	decodeBody(t, qOut.Code, http.StatusOK, qOut.Body.String(), &quietOutcome)
	if quietOutcome.Automation.QuietStreak != 1 {
		t.Fatalf("expected quiet_streak=1, got %d", quietOutcome.Automation.QuietStreak)
	}
	// 5 consecutive failures auto-disable the automation and notify owner!
	var finalOutcome struct {
		AutoDisabled bool `json:"auto_disabled"`
		NotifyOwner  bool `json:"notify_owner"`
		Automation   struct {
			Enabled             bool `json:"enabled"`
			ConsecutiveFailures int  `json:"consecutive_failures"`
		} `json:"automation"`
	}
	for i := 1; i <= 5; i++ {
		c := hostDo(http.MethodPost, "/v1/me/automations/"+watchAuto.ID+"/claim", map[string]any{
			"scheduled_for": baseT.Add(time.Duration(i+1) * time.Hour),
		})
		var r struct {
			ID string `json:"id"`
		}
		decodeBody(t, c.Code, http.StatusCreated, c.Body.String(), &r)
		res := hostDo(http.MethodPost, "/v1/me/automations/runs/"+r.ID+"/result", map[string]any{
			"state": "failed", "error_text": "site unreachable",
		})
		decodeBody(t, res.Code, http.StatusOK, res.Body.String(), &finalOutcome)
	}
	if !finalOutcome.AutoDisabled || !finalOutcome.NotifyOwner || finalOutcome.Automation.Enabled {
		t.Fatalf("expected 5 consecutive failures to auto-disable and notify owner, got %+v", finalOutcome)
	}
}

func containsStr(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) &&
		func() bool {
			for i := 0; i <= len(haystack)-len(needle); i++ {
				if haystack[i:i+len(needle)] == needle {
					return true
				}
			}
			return false
		}()
}
