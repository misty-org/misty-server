package app

import (
	"crypto/ecdsa"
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

// readAs reads the documents of some pages with a run's pass, the way the app does before the first use of a page.
func readAs(t *testing.T, client *attackClient, pass map[string]string, spaceID string, pages ...string) {
	t.Helper()
	for _, page := range pages {
		if answer := client.do(http.MethodGet, "/v1/me/runs/document?page="+page+"&space_id="+spaceID, nil, pass); answer.Code != http.StatusOK {
			t.Fatalf("reading the document of %s = %d %s", page, answer.Code, answer.Body.String())
		}
	}
}

// checkBotPasses gives two Bots a pass each and tries what neither may do. It answers the first one's.
func checkBotPasses(t *testing.T, server *Server, owner *attackClient, mac testkit.BoundSession, upPriv *ecdsa.PrivateKey, macID string, spaceA, spaceB *db.Space) map[string]string {
	t.Helper()
	// Create second Bot B to test H10 cross-Bot run-pass isolation + B7 zero-space Bot memory 403.
	botBCard := json.RawMessage(`{}`)
	botBPayload, _ := db.CanonicalBotCardPayload("bot_b", botBCard, 1)
	botBSig, _ := security.SignRecord(upPriv, security.DomainBotCard, botBPayload, 1, time.Now())
	decodeBody(t, owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_b", "default_device_id": macID, "usual_space_id": spaceB.ID,
		"name": "Bot B", "thread_id": "thr_b", "provider": "claude", "model": "sonnet",
		"instructions": "Helper", "permission_mode": "ask", "card_version": 1,
		"card_json": botBCard, "card_signature": botBSig, "signed_by_device_id": macID, "expected_revision": 0,
	}, nil).Code, http.StatusOK, "", nil)

	// Create jobs and run passes: Bot A gets spaceA; Bot B gets ZERO spaces ([]).
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/bot_a/jobs", map[string]any{
		"id": "job_a1", "session_id": "thr_a", "device_id": macID, "state": "running", "title": "A job",
		"plan": []string{"step 1"}, "done_when": []string{"done 1"},
	}, nil).Code, http.StatusCreated, "", nil)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/bot_b/jobs", map[string]any{
		"id": "job_b1", "session_id": "thr_b", "device_id": macID, "state": "running", "title": "B job",
	}, nil).Code, http.StatusCreated, "", nil)

	var passA, passB struct {
		Token string `json:"token"`
	}
	rpA := owner.do(http.MethodPost, "/v1/me/bots/bot_a/jobs/job_a1/run-pass", map[string]any{
		"bot_id": "bot_a", "device_id": macID, "capabilities": []string{"*"}, "allowed_space_ids": []string{spaceA.ID},
	}, nil)
	decodeBody(t, rpA.Code, http.StatusCreated, rpA.Body.String(), &passA)
	rpB := owner.do(http.MethodPost, "/v1/me/bots/bot_b/jobs/job_b1/run-pass", map[string]any{
		"bot_id": "bot_b", "device_id": macID, "capabilities": []string{"*"}, "allowed_space_ids": []string{},
	}, nil)
	decodeBody(t, rpB.Code, http.StatusCreated, rpB.Body.String(), &passB)

	authA := map[string]string{"Authorization": "Bearer " + passA.Token}
	authB := map[string]string{"Authorization": "Bearer " + passB.Token}

	// Owner writes a memory file in spaceA; zero-space Bot B gets 403 on list/get/search/write/request-public!
	memRec := owner.do(http.MethodPut, "/v1/me/memory-files", map[string]any{
		"space_id": spaceA.ID, "path": "notes.md", "content": "secret notes",
	}, nil)
	var mem struct {
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	decodeBody(t, memRec.Code, http.StatusCreated, memRec.Body.String(), &mem)

	readAs(t, owner, authB, "", "memory", "bots")
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/me/memory-files", nil},
		{http.MethodGet, "/v1/me/memory-files?space_id=" + spaceA.ID, nil},
		{http.MethodGet, "/v1/me/memory-files/" + mem.ID, nil},
		{http.MethodGet, "/v1/me/memory-files/search?q=secret", nil},
		{http.MethodPut, "/v1/me/memory-files", map[string]any{"space_id": spaceA.ID, "path": "x.md", "content": "x"}},
		{http.MethodPost, "/v1/me/memory-files/" + mem.ID + "/trash", map[string]any{"expected_version": mem.Version}},
		{http.MethodPost, "/v1/me/memory-files/" + mem.ID + "/request-public", map[string]any{"expected_version": mem.Version}},
	} {
		if rec := owner.do(tc.method, tc.path, tc.body, authB); rec.Code != http.StatusForbidden {
			t.Fatalf("zero-space Bot B %s %s = %d (%s), want 403", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Raw X-Misty-Run-Pass header MUST NOT authenticate without Bearer!
	rawReq := httptest.NewRequest(http.MethodGet, "/v1/me/memory-files/"+mem.ID, nil)
	rawReq.Header.Set("X-Misty-Run-Pass", passA.Token)
	rawRec := httptest.NewRecorder()
	server.Router.ServeHTTP(rawRec, rawReq)
	if rawRec.Code != http.StatusUnauthorized {
		t.Fatalf("raw X-Misty-Run-Pass header = %d (%s), want 401", rawRec.Code, rawRec.Body.String())
	}

	// B7: editing a message, commenting and making a channel wait for the owner. The rest is never for a run.
	readAs(t, owner, authA, "", "bots")
	readAs(t, owner, authA, spaceA.ID, "social", "tasks")
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/v1/spaces/" + spaceA.ID + "/messages/msg_1", map[string]any{"body": "edited"}},
		{http.MethodPut, "/v1/spaces/" + spaceA.ID + "/conversations/conv_1/messages/msg_1", map[string]any{"body": "edited"}},
		{http.MethodPost, "/v1/spaces/" + spaceA.ID + "/tasks/tsk_1/comments", map[string]any{"body": "comment"}},
		{http.MethodPatch, "/v1/spaces/" + spaceA.ID + "/task-comments/cmt_1", map[string]any{"body": "edit"}},
		{http.MethodPost, "/v1/space-invitations/tok_xyz", nil},
		{http.MethodPatch, "/v1/spaces/" + spaceA.ID, map[string]any{"name": "Renamed"}},
		{http.MethodPost, "/v1/spaces/" + spaceA.ID + "/conversations", map[string]any{"title": "New"}},
	} {
		if rec := owner.do(tc.method, tc.path, tc.body, authA); rec.Code != http.StatusForbidden {
			t.Fatalf("run pass %s %s = %d (%s), want 403", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// H10 + B3 + B4 + B10: Cross-Bot run-pass 403 + automation script canonical sig + approval answer canonical sig.
	autoRec := owner.do(http.MethodPost, "/v1/me/automations", map[string]any{
		"bot_id": "bot_a", "device_id": macID, "name": "Scripted Check",
		"cron_expr": "0 * * * *", "timezone": "UTC",
		"script_text": "echo ok", "script_tools_json": []string{"web.fetch"},
	}, nil)
	var auto struct {
		ID           string `json:"id"`
		ScriptSHA256 string `json:"script_sha256"`
	}
	decodeBody(t, autoRec.Code, http.StatusCreated, autoRec.Body.String(), &auto)

	// B3: raw hex rejected; canonical JSON accepted.
	badScriptSig, _ := security.SignRecord(upPriv, security.DomainAutomationScript, []byte(auto.ScriptSHA256), 1, time.Now())
	if rec := owner.do(http.MethodPost, "/v1/me/automations/"+auto.ID+"/approve-script", map[string]any{
		"device_id": macID, "script_approval_sig": badScriptSig,
	}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("raw-hex script approval = %d, want 403", rec.Code)
	}
	goodScriptSig, _ := security.SignRecord(upPriv, security.DomainAutomationScript,
		db.CanonicalAutomationScriptPayload(auto.ScriptSHA256), 1, time.Now())
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/automations/"+auto.ID+"/approve-script", map[string]any{
		"device_id": macID, "script_approval_sig": goodScriptSig,
	}, nil).Code, http.StatusOK, "", nil)

	// H10: Bot B cannot read/update/toggle/run Bot A's automation or read Bot A's jobs!
	if rec := owner.do(http.MethodGet, "/v1/me/automations/"+auto.ID, nil, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot GET automation = %d, want 403", rec.Code)
	}
	if rec := owner.do(http.MethodPatch, "/v1/me/automations/"+auto.ID, map[string]any{"name": "Hijack"}, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot PATCH automation = %d, want 403", rec.Code)
	}
	if rec := owner.do(http.MethodPost, "/v1/me/automations/"+auto.ID+"/enabled", map[string]any{"enabled": false}, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot enabled automation = %d, want 403", rec.Code)
	}
	if rec := owner.do(http.MethodPost, "/v1/me/automations/"+auto.ID+"/run-now", nil, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot run-now automation = %d, want 403", rec.Code)
	}
	if rec := owner.do(http.MethodGet, "/v1/me/bots/bot_a/jobs", nil, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot list jobs = %d, want 403", rec.Code)
	}
	if rec := owner.do(http.MethodGet, "/v1/me/bot-jobs/job_a1", nil, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot get job = %d, want 403", rec.Code)
	}
	// B10: PATCH automation with mismatched bot_id rejected 403; matching bot_id succeeds.
	if rec := owner.do(http.MethodPatch, "/v1/me/automations/"+auto.ID, map[string]any{"bot_id": "bot_b", "name": "Mismatch"}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched bot_id on PATCH automation = %d, want 403", rec.Code)
	}
	decodeBody(t, owner.do(http.MethodPatch, "/v1/me/automations/"+auto.ID, map[string]any{"bot_id": "bot_a", "name": "Scripted Check v2"}, nil).Code, http.StatusOK, "", nil)

	// B10: RecordAutomationRunResult accepts scheduled_for + rejects cross-Bot run pass.
	runNowRec := owner.do(http.MethodPost, "/v1/me/automations/"+auto.ID+"/run-now", nil, authA)
	var autoRun struct {
		ID string `json:"id"`
	}
	decodeBody(t, runNowRec.Code, http.StatusCreated, runNowRec.Body.String(), &autoRun)
	// It waits until the Bot's computer claims it.
	claimRec := hostRequest(t, server, mac, http.MethodPost, "/v1/me/automations/"+auto.ID+"/claim", map[string]any{"requested": true})
	decodeBody(t, claimRec.Code, http.StatusCreated, claimRec.Body.String(), nil)
	if rec := owner.do(http.MethodPost, "/v1/me/automations/runs/"+autoRun.ID+"/result", map[string]any{
		"state": "completed", "scheduled_for": time.Now().UTC(),
	}, authB); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-Bot automation run result = %d, want 403", rec.Code)
	}
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/automations/runs/"+autoRun.ID+"/result", map[string]any{
		"state": "completed", "scheduled_for": time.Now().UTC(),
	}, authA).Code, http.StatusOK, "", nil)

	// B4: Question approval answer verified strictly against canonical {"decision":...,"question_id":...}.
	qRec := owner.do(http.MethodPost, "/v1/me/bots/questions", map[string]any{
		"action": "memory.request_public", "summary": "Publish?",
	}, authA)
	var q struct {
		ID string `json:"id"`
	}
	decodeBody(t, qRec.Code, http.StatusCreated, qRec.Body.String(), &q)
	qSig, _ := security.SignRecord(upPriv, security.DomainApprovalAnswer, db.CanonicalApprovalAnswerPayload(q.ID, "allowed_once"), 1, time.Now())
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/questions/"+q.ID+"/answer", map[string]any{
		"decision": "allowed_once", "device_id": macID, "answer_signature": qSig,
	}, nil).Code, http.StatusOK, "", nil)
	return authA
}

// checkBotConversations looks at the first conversation of the lead Bot that was just made, and tries for a second lead.
func checkBotConversations(t *testing.T, owner *attackClient, upPriv *ecdsa.PrivateKey, macID string) {
	t.Helper()
	payload, _ := db.CanonicalBotCardPayload("bot_second", json.RawMessage(`{}`), 1)
	signature, _ := security.SignRecord(upPriv, security.DomainBotCard, payload, 1, time.Now())
	if rec := owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_second", "default_device_id": macID, "name": "Second", "thread_id": "thr_second", "provider": "claude",
		"card_version": 1, "card_json": json.RawMessage(`{}`), "card_signature": signature, "signed_by_device_id": macID, "is_lead": true,
	}, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "lead_exists") {
		t.Fatalf("a second lead Bot = %d (%s), want 409 lead_exists", rec.Code, rec.Body.String())
	}
	rec := owner.do(http.MethodGet, "/v1/me/bot-conversations", nil, nil)
	var list struct {
		Conversations []db.BotConversation `json:"conversations"`
	}
	decodeBody(t, rec.Code, http.StatusOK, rec.Body.String(), &list)
	for _, conversation := range list.Conversations {
		if conversation.ID == "thr_start" && conversation.BotID == "bot_start" && conversation.Title == "" && conversation.State == "idle" {
			return
		}
	}
	t.Fatalf("a new Bot's first conversation isn't in %+v", list.Conversations)
}
