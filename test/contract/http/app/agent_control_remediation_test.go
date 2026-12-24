package app

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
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

func seedConfirmedDeviceBothKeys(t *testing.T, server *Server, userID, deviceID string) (*ecdsa.PrivateKey, string, *ecdsa.PrivateKey, string) {
	t.Helper()
	upPriv, upJKT, upJWK := genDeviceKeyPair(t)
	bgPriv, bgJKT, bgJWK := genDeviceKeyPair(t)
	_, err := server.Database.Conn.Exec(`
		INSERT INTO account_devices (user_id, device_id, name, platform, user_present_jkt, user_present_jwk, background_jkt, background_jwk, confirmed_at, last_seen_at)
		VALUES ($1, $2, 'Rem Mac', 'macos', $3, $4::jsonb, $5, $6::jsonb, now(), now())
		ON CONFLICT (user_id, device_id) DO UPDATE SET confirmed_at = now(), revoked_at = NULL,
			user_present_jkt = $3, user_present_jwk = $4::jsonb, background_jkt = $5, background_jwk = $6::jsonb
	`, userID, deviceID, upJKT, string(upJWK), bgJKT, string(bgJWK))
	if err != nil {
		t.Fatalf("seed confirmed device: %v", err)
	}
	return upPriv, upJKT, bgPriv, bgJKT
}

func hostRequest(t *testing.T, server *Server, sess testkit.BoundSession, method, path string, body any) *httptest.ResponseRecorder {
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
	req.RemoteAddr = "198.51.100.77:4000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "DPoP "+sess.Access)
	req.Header.Set("DPoP", sess.Key.Proof(method, path, sess.Access))
	rec := httptest.NewRecorder()
	server.Router.ServeHTTP(rec, req)
	return rec
}

func TestRemediationSecurityTrustAndCanonicalPayloads(t *testing.T) {
	server := attackServer(t)
	ctx := context.Background()

	owner := registerAttackUser(t, server, "rem_sec_owner", "198.51.100.70:4000")
	var me struct {
		ID string `json:"id"`
	}
	decodeBody(t, owner.do(http.MethodGet, "/v1/me", nil, nil).Code, http.StatusOK,
		owner.do(http.MethodGet, "/v1/me", nil, nil).Body.String(), &me)

	macID := "dev_33333333-3333-4333-8333-333333333333"
	phoneID := "dev_44444444-4444-4444-8444-444444444444"
	upPriv, upJKT, bgPriv, bgJKT := seedConfirmedDeviceBothKeys(t, server, me.ID, macID)
	hostSess := testkit.NewDeviceSession(t, server.Database, me.ID, "Rem Mac", macID)
	_, _ = server.Database.Conn.Exec(`UPDATE sessions SET device_confirmed_at = now() WHERE token_hash = $1`, security.HashToken(hostSess.SID))
	_, _ = server.Database.Conn.Exec(`UPDATE sessions SET device_id = $2, device_confirmed_at = now() WHERE user_id = $1`, me.ID, macID)

	// B6: SessionDeviceConfirmed fails CLOSED for unknown/missing session hash.
	if ok, err := server.Database.SessionDeviceConfirmed(ctx, me.ID, security.HashToken("nonexistent-session")); err != nil || ok {
		t.Fatalf("SessionDeviceConfirmed(missing) = (%v, %v), want (false, nil)", ok, err)
	}

	// H2: HelloAccountDevice MUST NOT overwrite pinned keys on a confirmed device.
	_, attackerUpJKT, attackerUpJWK := genDeviceKeyPair(t)
	_, attackerBgJKT, attackerBgJWK := genDeviceKeyPair(t)
	if _, err := server.Database.HelloAccountDevice(ctx, me.ID, hostSess.PublicID(), db.AccountDevice{
		ID: macID, Name: "Rem Mac", Platform: "macos",
		UserPresentJKT: attackerUpJKT, UserPresentJWK: attackerUpJWK,
	}); !errors.Is(err, db.ErrDeviceMismatch) {
		t.Fatalf("HelloAccountDevice different user_present_jkt = %v, want ErrDeviceMismatch", err)
	}
	if _, err := server.Database.HelloAccountDevice(ctx, me.ID, hostSess.PublicID(), db.AccountDevice{
		ID: macID, Name: "Rem Mac", Platform: "macos",
		BackgroundJKT: attackerBgJKT, BackgroundJWK: attackerBgJWK,
	}); !errors.Is(err, db.ErrDeviceMismatch) {
		t.Fatalf("HelloAccountDevice different background_jkt = %v, want ErrDeviceMismatch", err)
	}
	devs, err := server.Database.AccountDevices(ctx, me.ID)
	if err != nil || len(devs) == 0 || devs[0].UserPresentJKT != upJKT || devs[0].BackgroundJKT != bgJKT {
		t.Fatalf("pinned keys altered after rejected HelloAccountDevice: %+v %v", devs, err)
	}

	// B6 + B2: Unconfirmed device gate on ChangePassword, PushTargets, GET /me, GET /me/devices/confirmations;
	// allowed on POST /v1/me/devices/confirmations.
	unconf := &attackClient{t: t, server: server, address: "198.51.100.71:4000"}
	loginRec := unconf.do(http.MethodPost, "/v1/login", map[string]string{
		"email": attackEmail("rem_sec_owner"), "password": "correct horse battery staple",
	}, nil)
	unconf.cookies = loginRec.Result().Cookies()

	if rec := unconf.do(http.MethodPut, "/v1/me/password", map[string]string{
		"current_password": "correct horse battery staple", "new_password": "new-secure-password-1!",
	}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unconfirmed PUT /v1/me/password = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if rec := unconf.do(http.MethodGet, "/v1/me", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unconfirmed GET /v1/me = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if rec := unconf.do(http.MethodGet, "/v1/me/devices/confirmations", nil, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unconfirmed GET /v1/me/devices/confirmations = %d (%s), want 403", rec.Code, rec.Body.String())
	}

	_, pUpJKT, pUpJWK := genDeviceKeyPair(t)
	_, pBgJKT, pBgJWK := genDeviceKeyPair(t)
	confRec := unconf.do(http.MethodPost, "/v1/me/devices/confirmations", map[string]any{
		"device_id": phoneID, "name": "Rem iPhone", "platform": "ios",
		"user_present_jkt": pUpJKT, "user_present_jwk": json.RawMessage(pUpJWK),
		"background_jkt": pBgJKT, "background_jwk": json.RawMessage(pBgJWK),
	}, nil)
	var confOut struct {
		Confirmation struct {
			ID string `json:"id"`
		} `json:"confirmation"`
		ShortCode string `json:"short_code"`
	}
	decodeBody(t, confRec.Code, http.StatusCreated, confRec.Body.String(), &confOut)
	// Confirm via canonical JSON payload & revoke via canonical JSON payload.
	confirmSig, _ := security.SignRecord(upPriv, security.DomainDeviceConfirm,
		db.DeviceConfirmSignPayload(confOut.Confirmation.ID, phoneID, pUpJKT, pBgJKT), 1, time.Now())
	decodeBody(t, hostRequest(t, server, hostSess, http.MethodPost,
		"/v1/me/devices/confirmations/"+confOut.Confirmation.ID+"/confirm",
		map[string]any{"short_code": confOut.ShortCode, "signed_note": confirmSig}).Code, http.StatusOK, "", nil)
	revokeSig, _ := security.SignRecord(upPriv, security.DomainDeviceRevoke,
		db.DeviceRevokeSignPayload(phoneID), 1, time.Now())
	decodeBody(t, hostRequest(t, server, hostSess, http.MethodPost,
		"/v1/me/devices/"+phoneID+"/revoke",
		map[string]any{"password": "correct horse battery staple", "signed_note": revokeSig}).Code, http.StatusOK, "", nil)

	// B1: Bot card canonical payload + background_jkt allowed ONLY for verified downgrades.
	spaceA, err := server.Database.TestingCreateSpace(ctx, me.ID, "Space Alpha")
	if err != nil {
		t.Fatal(err)
	}
	spaceB, err := server.Database.TestingCreateSpace(ctx, me.ID, "Space Beta")
	if err != nil {
		t.Fatal(err)
	}

	v1Card := json.RawMessage(`{"allowed_sites":["a.example","b.example"],"allowed_spaces":["` + spaceA.ID + `"],"has_command_line":false,"permission_mode":"approved_ahead"}`)
	v1Payload, _ := db.CanonicalBotCardPayload("bot_a", v1Card, 1)
	bgV1Sig, _ := security.SignRecord(bgPriv, security.DomainBotCard, v1Payload, 1, time.Now())
	upV1Sig, _ := security.SignRecord(upPriv, security.DomainBotCard, v1Payload, 1, time.Now())

	// Creation with background_jkt MUST be rejected (403)!
	if rec := owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_a", "default_device_id": macID, "usual_space_id": spaceA.ID,
		"name": "Bot A", "thread_id": "thr_a", "provider": "claude", "model": "sonnet",
		"instructions": "Work", "permission_mode": "approved_ahead", "daily_minutes_limit": 120,
		"daily_usd_limit_cents": 500, "card_version": 1, "card_json": v1Card,
		"card_signature": bgV1Sig, "signed_by_device_id": macID, "expected_revision": 0,
	}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("bot creation signed with background_jkt = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	// Creation with user_present_jkt succeeds.
	decodeBody(t, owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_a", "default_device_id": macID, "usual_space_id": spaceA.ID,
		"name": "Bot A", "thread_id": "thr_a", "provider": "claude", "model": "sonnet",
		"instructions": "Work", "permission_mode": "approved_ahead", "daily_minutes_limit": 120,
		"daily_usd_limit_cents": 500, "card_version": 1, "card_json": v1Card,
		"card_signature": upV1Sig, "signed_by_device_id": macID, "expected_revision": 0,
	}, nil).Code, http.StatusOK, "", nil)

	// Verified downgrade signed with background_jkt succeeds!
	v2Card := json.RawMessage(`{"allowed_sites":["a.example"],"allowed_spaces":["` + spaceA.ID + `"],"has_command_line":false,"permission_mode":"ask"}`)
	v2Payload, _ := db.CanonicalBotCardPayload("bot_a", v2Card, 2)
	bgV2Sig, _ := security.SignRecord(bgPriv, security.DomainBotCard, v2Payload, 2, time.Now())
	decodeBody(t, owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_a", "default_device_id": macID, "usual_space_id": spaceA.ID,
		"name": "Bot A", "thread_id": "thr_a", "provider": "claude", "model": "sonnet",
		"instructions": "Work", "permission_mode": "ask", "daily_minutes_limit": 60,
		"daily_usd_limit_cents": 200, "card_version": 2, "card_json": v2Card,
		"card_signature": bgV2Sig, "signed_by_device_id": macID, "expected_revision": 1,
	}, nil).Code, http.StatusOK, "", nil)

	// Power elevation (has_command_line: true) signed with background_jkt MUST be rejected (403)!
	v3Card := json.RawMessage(`{"allowed_sites":["a.example"],"allowed_spaces":["` + spaceA.ID + `"],"has_command_line":true,"permission_mode":"ask"}`)
	v3Payload, _ := db.CanonicalBotCardPayload("bot_a", v3Card, 3)
	bgV3Sig, _ := security.SignRecord(bgPriv, security.DomainBotCard, v3Payload, 3, time.Now())
	if rec := owner.do(http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_a", "default_device_id": macID, "usual_space_id": spaceA.ID,
		"name": "Bot A", "thread_id": "thr_a", "provider": "claude", "model": "sonnet",
		"instructions": "Work", "permission_mode": "ask", "daily_minutes_limit": 60,
		"daily_usd_limit_cents": 200, "card_version": 3, "card_json": v3Card,
		"card_signature": bgV3Sig, "signed_by_device_id": macID, "expected_revision": 2,
	}, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("elevation signed with background_jkt = %d (%s), want 403", rec.Code, rec.Body.String())
	}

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

	// B7: Run pass blocked on message edit, task comments, space invitations, PATCH space, POST conversations.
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

	// B10 + H6: Job field aliases, Exchange cancel, Bot Group archive, Page calendar_event_id & restore.
	decodeBody(t, owner.do(http.MethodPatch, "/v1/me/bot-jobs/job_a1/progress", map[string]any{
		"plan": []string{"s1", "s2"}, "done_when": []string{"d1"}, "recorded_facts": []string{"f1"},
	}, authA).Code, http.StatusOK, "", nil)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bot-jobs/job_a1/complete", map[string]any{
		"report": map[string]any{"summary": "all good"}, "recorded_facts": []string{"f1"},
	}, authA).Code, http.StatusOK, "", nil)

	exRec := owner.do(http.MethodPost, "/v1/me/bots/exchanges", map[string]any{
		"kind": "ask", "from_bot_id": "bot_a", "to_bot_id": "bot_b", "request_text": "Need status",
	}, nil)
	var ex struct {
		ID string `json:"id"`
	}
	decodeBody(t, exRec.Code, http.StatusCreated, exRec.Body.String(), &ex)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bots/exchanges/"+ex.ID+"/cancel", nil, nil).Code, http.StatusOK, "", nil)

	grpRec := owner.do(http.MethodPost, "/v1/me/bot-groups", map[string]any{
		"name": "Ops Crew", "bot_ids": []string{"bot_a", "bot_b"},
	}, nil)
	var grp struct {
		ID string `json:"id"`
	}
	decodeBody(t, grpRec.Code, http.StatusCreated, grpRec.Body.String(), &grp)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/bot-groups/"+grp.ID+"/archive", nil, nil).Code, http.StatusOK, "", nil)

	// B9: Calendar range, availability slots, changes aliases, restore, and page calendar_event_id + restore.
	decodeBody(t, owner.do(http.MethodPut, "/v1/me/calendar/settings", map[string]any{
		"timezone": "UTC",
		"usable_hours": []map[string]any{
			{"day": 1, "start": "09:00", "end": "12:00"},
		},
		"max_session_minutes": 90, "reminder_minutes_before": 15,
	}, nil).Code, http.StatusOK, "", nil)

	monStart := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	monBusyEnd := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	monEnd := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	evRec := owner.do(http.MethodPost, "/v1/me/calendar/events", map[string]any{
		"kind": "event", "title": "Standup", "start_at": monStart, "end_at": monBusyEnd,
		"recurrence": map[string]any{}, "moved_note": "", "unscheduled_reason": "",
	}, nil)
	var evOut struct {
		Event struct {
			ID string `json:"id"`
		} `json:"event"`
	}
	decodeBody(t, evRec.Code, http.StatusCreated, evRec.Body.String(), &evOut)

	// Calendar availability: 09:00-12:00 minus 09:00-10:00 => one 120-minute slot [10:00..12:00]!
	availRec := owner.do(http.MethodGet,
		"/v1/me/calendar/availability?from="+monStart.Format(time.RFC3339)+"&to="+monEnd.Format(time.RFC3339)+"&min_minutes=60",
		nil, nil)
	var avail struct {
		Timezone string `json:"timezone"`
		Slots    []struct {
			Minutes int `json:"minutes"`
		} `json:"slots"`
		Shortfalls []any `json:"shortfalls"`
	}
	decodeBody(t, availRec.Code, http.StatusOK, availRec.Body.String(), &avail)
	if avail.Timezone != "UTC" || len(avail.Slots) != 1 || avail.Slots[0].Minutes != 120 {
		t.Fatalf("unexpected calendar availability: %+v", avail)
	}

	// Calendar range returns settings, events, expanded, assigned_tasks, suggestions, shortfalls!
	rangeRec := owner.do(http.MethodGet,
		"/v1/me/calendar/range?from="+monStart.Format(time.RFC3339)+"&to="+monEnd.Format(time.RFC3339),
		nil, nil)
	var rng map[string]any
	decodeBody(t, rangeRec.Code, http.StatusOK, rangeRec.Body.String(), &rng)
	for _, key := range []string{"settings", "events", "expanded", "assigned_tasks", "suggestions", "shortfalls"} {
		if _, ok := rng[key]; !ok {
			t.Fatalf("GET /v1/me/calendar/range missing key %q: %s", key, rangeRec.Body.String())
		}
	}

	// Calendar changes & PATCH accept event_id, recurrence, revision, moved_note, unscheduled_reason!
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/calendar/changes", map[string]any{
		"items": []map[string]any{{
			"op": "update", "event_id": evOut.Event.ID, "title": "Standup v2",
			"recurrence": map[string]any{}, "revision": 1, "moved_note": "shifted", "unscheduled_reason": "",
		}},
	}, nil).Code, http.StatusOK, "", nil)
	decodeBody(t, owner.do(http.MethodPatch, "/v1/me/calendar/events/"+evOut.Event.ID, map[string]any{
		"event_id": evOut.Event.ID, "title": "Standup v3", "recurrence": map[string]any{},
		"revision": 2, "moved_note": "shifted again",
	}, nil).Code, http.StatusOK, "", nil)

	// Calendar trash + restore (owner succeeds).
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/calendar/events/"+evOut.Event.ID+"/trash", nil, nil).Code, http.StatusNoContent, "", nil)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/calendar/events/"+evOut.Event.ID+"/restore", nil, nil).Code, http.StatusOK, "", nil)

	// Page create with optional calendar_event_id + trash + restore!
	pgRec := owner.do(http.MethodPost, "/v1/me/pages", map[string]any{
		"title": "Meeting Notes", "body": "Agenda", "calendar_event_id": evOut.Event.ID,
	}, nil)
	var pg struct {
		ID string `json:"id"`
	}
	decodeBody(t, pgRec.Code, http.StatusCreated, pgRec.Body.String(), &pg)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/pages/"+pg.ID+"/trash", nil, nil).Code, http.StatusNoContent, "", nil)
	decodeBody(t, owner.do(http.MethodPost, "/v1/me/pages/"+pg.ID+"/restore", nil, nil).Code, http.StatusOK, "", nil)
}
