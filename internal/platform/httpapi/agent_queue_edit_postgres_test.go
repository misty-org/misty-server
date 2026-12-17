package api

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestQueueEditHTTPProtectsHeldAndStaleClaims(t *testing.T) {
	f := newSpaceRouteFixture(t)
	user, space := f.owner, f.space.ID
	channels, err := f.database.SpaceConversations(t.Context(), user, space)
	if err != nil || len(channels) == 0 {
		t.Fatalf("channel: %v", err)
	}
	channel := channels[0].ID
	threads, err := f.database.AgentThreads(t.Context(), user, space, channel)
	if err != nil || len(threads) == 0 {
		t.Fatalf("thread: %v", err)
	}
	thread := threads[0].ID
	rt := NewRealtimeService(f.database, "")
	client := &RealtimeClient{UserID: user, DeviceID: hostTestLaptop, sessionClient: db.SessionClientDesktop, Send: make(chan []byte, 64), Done: make(chan struct{})}
	rt.Register(client)
	defer rt.Unregister(client)
	service := NewAgentThreadService(f.database, rt, nil)
	pattern := "/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}/queue/{entryID}"
	f.router.Post(pattern+"/edit-hold", service.QueueEditHold())
	f.router.Patch(pattern, service.QueueEntry())
	f.router.Post(pattern+"/claim", service.Claim())
	send := func(nonce string) db.AgentSent {
		row, err := f.database.SendAgentThreadMessage(t.Context(), user, space, channel, thread, db.AgentSend{ClientNonce: nonce, Body: json.RawMessage(`{"v":1,"text":"before"}`), ConnectionID: client.ConnectionID}, rt)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	if !send("msg_initial").Lease {
		t.Fatal("missing initial lease")
	}
	row := send("msg_second").Queued
	if row == nil {
		t.Fatal("message was not queued")
	}
	path := "/spaces/" + space + "/conversations/" + channel + "/agent-threads/" + thread + "/queue/" + row.ID
	call := func(method, tail string, body map[string]any, status int) map[string]any {
		t.Helper()
		rec := f.do(user, method, path+tail, body)
		if rec.Code != status {
			t.Fatalf("%s %s returned %d %s", method, tail, rec.Code, rec.Body.String())
		}
		var reply map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	first := uuid.NewString()
	hold := map[string]any{"expected_revision": row.Revision, "edit_id": first, "action": "acquire"}
	if call("POST", "/edit-hold", hold, 200)["status"] != "held" {
		t.Fatal("acquire")
	}
	hold["action"] = "renew"
	if call("POST", "/edit-hold", hold, 200)["status"] != "held" {
		t.Fatal("renew")
	}
	if ok, err := f.database.ReleaseAgentLease(t.Context(), thread, client.ConnectionID); err != nil || !ok {
		t.Fatalf("lease release: %v", err)
	}
	claim := map[string]any{"connection_id": client.ConnectionID, "expected_revision": row.Revision}
	call("POST", "/claim", claim, 409)
	save := map[string]any{"body": map[string]any{"v": 1, "text": "after"}, "expected_revision": row.Revision, "edit_id": uuid.NewString()}
	call("PATCH", "", save, 409)
	save["edit_id"] = first
	saved := call("PATCH", "", save, 200)
	if saved["revision"] == nil || saved["revision"] == row.Revision || saved["edit_id"] != nil {
		t.Fatal("invalid public revision")
	}
	call("PATCH", "", save, 409)
	call("POST", "/claim", claim, 409)
	claim["expected_revision"] = saved["revision"]
	sent := call("POST", "/claim", claim, 201)
	if sent["lease"] != true || sent["message"].(map[string]any)["body"].(map[string]any)["text"] != "after" {
		t.Fatal("expected exactly the saved prompt")
	}
	if ok, err := f.database.ReleaseAgentLease(t.Context(), thread, client.ConnectionID); err != nil || !ok {
		t.Fatalf("final lease release: %v", err)
	}
	rt.dropAgentLease(client.ConnectionID, thread)
}
