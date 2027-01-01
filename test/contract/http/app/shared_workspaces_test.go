package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

const (
	sharedOwnerMacID   = "dev_33333333-3333-4333-8333-333333333331"
	sharedOwnerPhoneID = "dev_33333333-3333-4333-8333-333333333332"
	sharedMateMacID    = "dev_33333333-3333-4333-8333-333333333333"
)

func confirmedHostClient(t *testing.T, server *Server, userID, deviceID, name, platform string) func(method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	_, upJKT, upJWK := genDeviceKeyPair(t)
	_, bgJKT, bgJWK := genDeviceKeyPair(t)
	if _, err := server.Database.Conn.Exec(`
		INSERT INTO account_devices (user_id, device_id, name, platform, user_present_jkt, user_present_jwk, background_jkt, background_jwk, confirmed_at, last_seen_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8::jsonb, now(), now())
		ON CONFLICT (user_id, device_id) DO UPDATE SET confirmed_at = now(), revoked_at = NULL, platform = $4
	`, userID, deviceID, name, platform, upJKT, string(upJWK), bgJKT, string(bgJWK)); err != nil {
		t.Fatal(err)
	}
	sess := testkit.NewDeviceSession(t, server.Database, userID, name, deviceID)
	if _, err := server.Database.Conn.Exec(`UPDATE sessions SET device_confirmed_at = now() WHERE token_hash = $1`, security.HashToken(sess.SID)); err != nil {
		t.Fatal(err)
	}
	return func(method, path string, body any) *httptest.ResponseRecorder {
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
		req.RemoteAddr = "198.51.100.80:4000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "DPoP "+sess.Access)
		req.Header.Set("DPoP", sess.Key.Proof(method, path, sess.Access))
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)
		return rec
	}
}

func TestSharedWorkspacesHTTPLifecycleAndRunPassRefusal(t *testing.T) {
	server := attackServer(t)
	ctx := context.Background()

	owner := registerAttackUser(t, server, "sw_http_owner", "198.51.100.81:4000")
	mate := registerAttackUser(t, server, "sw_http_mate", "198.51.100.82:4000")
	outsider := registerAttackUser(t, server, "sw_http_out", "198.51.100.83:4000")

	var ownerMe, mateMe struct {
		ID string `json:"id"`
	}
	ownerMeRec := owner.do(http.MethodGet, "/v1/me", nil, nil)
	decodeBody(t, ownerMeRec.Code, http.StatusOK, ownerMeRec.Body.String(), &ownerMe)
	mateMeRec := mate.do(http.MethodGet, "/v1/me", nil, nil)
	decodeBody(t, mateMeRec.Code, http.StatusOK, mateMeRec.Body.String(), &mateMe)

	ownerMac := confirmedHostClient(t, server, ownerMe.ID, sharedOwnerMacID, "Owner Mac", "macos")
	ownerPhone := confirmedHostClient(t, server, ownerMe.ID, sharedOwnerPhoneID, "Owner Phone", "ios")
	mateMac := confirmedHostClient(t, server, mateMe.ID, sharedMateMacID, "Mate Mac", "macos")
	_, _ = server.Database.Conn.Exec(`UPDATE sessions SET device_id = $2, device_confirmed_at = now() WHERE user_id = $1 AND COALESCE(device_id, '') = ''`, ownerMe.ID, sharedOwnerMacID)
	_, _ = server.Database.Conn.Exec(`UPDATE sessions SET device_id = $2, device_confirmed_at = now() WHERE user_id = $1 AND COALESCE(device_id, '') = ''`, mateMe.ID, sharedMateMacID)

	space, err := server.Database.TestingCreateSpace(ctx, ownerMe.ID, "Shared HTTP Space")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := server.Database.TestingInviteToSpace(ctx, ownerMe.ID, space.ID, attackEmail("sw_http_mate"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.Database.RespondToSpaceInvite(ctx, mateMe.ID, inv.ID, true); err != nil {
		t.Fatal(err)
	}

	base := "/v1/spaces/" + space.ID + "/shared-workspaces"
	wsPath := base + "/sw_http_1"

	// Outsider cannot list or create shared workspaces.
	if rec := outsider.do(http.MethodGet, base, nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("outsider GET shared-workspaces = %d, want 404", rec.Code)
	}

	// Owner creates shared workspace.
	createRec := ownerMac(http.MethodPost, base, map[string]any{
		"id": "sw_http_1", "name": "API Repo", "repo_url": "https://github.com/acme/api.git",
		"base_branch": "main", "branch": "misty/shared/api-http",
		"setup": []map[string]any{{"argv": []string{"go", "mod", "download"}}}, "engine_id": "claude",
	})
	decodeBody(t, createRec.Code, http.StatusCreated, createRec.Body.String(), nil)

	// Phone picks Mac (cannot set ready=true); Mac finishes checklist -> ready=true.
	pickRec := ownerPhone(http.MethodPut, wsPath+"/me", map[string]any{
		"device_id": sharedOwnerMacID, "project_ready": true, "setup_version": 1, "agent_ready": true,
	})
	var picked db.SharedWorkspace
	decodeBody(t, pickRec.Code, http.StatusOK, pickRec.Body.String(), &picked)
	if len(picked.Members) != 1 || picked.Members[0].Ready {
		t.Fatalf("phone pick should not mark ready: %+v", picked.Members)
	}
	joinOwner := ownerMac(http.MethodPut, wsPath+"/me", map[string]any{
		"device_id": sharedOwnerMacID, "project_ready": true, "setup_version": 1, "agent_ready": true,
	})
	decodeBody(t, joinOwner.Code, http.StatusOK, joinOwner.Body.String(), nil)
	joinMate := mateMac(http.MethodPut, wsPath+"/me", map[string]any{
		"device_id": sharedMateMacID, "project_ready": true, "setup_version": 1, "agent_ready": true,
	})
	decodeBody(t, joinMate.Code, http.StatusOK, joinMate.Body.String(), nil)

	// Create chat, queue turns, reorder, claim on sender's computer, live show, cancel, stop & resume.
	decodeBody(t, ownerMac(http.MethodPost, wsPath+"/chats", map[string]any{"id": "sc_h1", "title": "Build"}).Code, http.StatusCreated, "", nil)
	decodeBody(t, ownerMac(http.MethodPost, wsPath+"/turns", map[string]any{"id": "st_h1", "chat_id": "sc_h1", "text": "Fix bug"}).Code, http.StatusCreated, "", nil)
	decodeBody(t, mateMac(http.MethodPost, wsPath+"/turns", map[string]any{"id": "st_h2", "chat_id": "sc_h1", "text": "Add test"}).Code, http.StatusCreated, "", nil)
	if rec := mateMac(http.MethodPut, wsPath+"/queue", map[string]any{"turn_ids": []string{"st_h2", "st_h1"}}); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT queue = %d %s", rec.Code, rec.Body.String())
	}
	// Wrong device_id in body rejected with 403 device_mismatch.
	if rec := mateMac(http.MethodPost, wsPath+"/next", map[string]any{"device_id": sharedOwnerMacID}); rec.Code != http.StatusForbidden {
		t.Fatalf("device mismatch on /next = %d, want 403", rec.Code)
	}
	// Non-head member gets 204; head member gets 200 with st_h2.
	if rec := ownerMac(http.MethodPost, wsPath+"/next", map[string]any{"device_id": sharedOwnerMacID}); rec.Code != http.StatusNoContent {
		t.Fatalf("non-head /next = %d, want 204", rec.Code)
	}
	nextRec := mateMac(http.MethodPost, wsPath+"/next", map[string]any{"device_id": sharedMateMacID})
	var claimed db.SharedTurn
	decodeBody(t, nextRec.Code, http.StatusOK, nextRec.Body.String(), &claimed)
	if claimed.ID != "st_h2" || claimed.State != "running" {
		t.Fatalf("claimed = %+v", claimed)
	}
	showRec := mateMac(http.MethodPut, wsPath+"/turns/st_h2", map[string]any{"document": map[string]any{"text": "working"}, "change": 1})
	decodeBody(t, showRec.Code, http.StatusOK, showRec.Body.String(), nil)
	// Owner cancels mate's running turn -> heartbeat returns stop=true.
	if rec := ownerMac(http.MethodPost, wsPath+"/turns/st_h2/cancel", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("cancel running turn = %d %s", rec.Code, rec.Body.String())
	}
	hbRec := mateMac(http.MethodPost, wsPath+"/turns/st_h2/heartbeat", nil)
	var word db.SharedWord
	decodeBody(t, hbRec.Code, http.StatusOK, hbRec.Body.String(), &word)
	if !word.Stop {
		t.Fatalf("heartbeat after cancel = %+v, want stop=true", word)
	}
	// Finishing with push_failed stops workspace; resuming brings it back to active.
	if rec := mateMac(http.MethodPost, wsPath+"/turns/st_h2/finish", map[string]any{"state": "failed", "reason": "push_failed"}); rec.Code != http.StatusNoContent {
		t.Fatalf("finish push_failed = %d %s", rec.Code, rec.Body.String())
	}
	getRec := ownerMac(http.MethodGet, wsPath, nil)
	var stopped db.SharedWorkspace
	decodeBody(t, getRec.Code, http.StatusOK, getRec.Body.String(), &stopped)
	if stopped.State != "stopped" || stopped.StopReason != "push_failed" {
		t.Fatalf("workspace after push_failed = %+v", stopped)
	}
	resRec := mateMac(http.MethodPatch, wsPath, map[string]any{"state": "active"})
	var resumed db.SharedWorkspace
	decodeBody(t, resRec.Code, http.StatusOK, resRec.Body.String(), &resumed)
	if resumed.State != "active" {
		t.Fatalf("workspace after resume = %+v", resumed)
	}

	// An agent may list and read the chats of a shared workspace (chats.shared_list, chats.shared_read) under that
	// Space's permissions, and is refused (403 run_pass_forbidden) on every other route.
	started, err := server.Database.StartRun(ctx, ownerMe.ID, db.StartRunInput{
		ID: "run_sw_refuse_" + attackRun, Kind: "agent", SessionID: "chat_sw", DeviceID: sharedOwnerMacID, Given: permit.Open(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pass := map[string]string{"Authorization": "Bearer " + started.Pass.Token}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, base, map[string]any{"id": "sw_agent", "name": "No"}},
		{http.MethodGet, wsPath, nil},
		{http.MethodPatch, wsPath, map[string]any{"name": "Renamed"}},
		{http.MethodPut, wsPath + "/me", map[string]any{"device_id": sharedOwnerMacID}},
		{http.MethodDelete, wsPath + "/me", nil},
		{http.MethodPost, wsPath + "/chats", map[string]any{"id": "sc_no", "title": "No"}},
		{http.MethodPost, wsPath + "/turns", map[string]any{"id": "st_no", "chat_id": "sc_h1", "text": "No"}},
		{http.MethodPut, wsPath + "/queue", map[string]any{"turn_ids": []string{"st_h1"}}},
		{http.MethodPost, wsPath + "/next", map[string]any{"device_id": sharedOwnerMacID}},
		{http.MethodPut, wsPath + "/turns/st_h1", map[string]any{"document": map[string]any{}}},
		{http.MethodPost, wsPath + "/turns/st_h1/finish", map[string]any{"state": "done"}},
	} {
		rec := owner.do(tc.method, tc.path, tc.body, pass)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "run_pass_forbidden") {
			t.Fatalf("run pass %s %s = %d %s, want 403 run_pass_forbidden", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
