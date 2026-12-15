package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestPhoneAgentRunHTTPAndRealtimeWithoutDesktop(t *testing.T) {
	f := newSpaceRouteFixture(t)
	ctx := t.Context()
	user, space := f.owner, f.space.ID
	channels, err := f.database.SpaceConversations(ctx, user, space)
	if err != nil || len(channels) == 0 {
		t.Fatalf("main channel: %v", err)
	}
	channel := channels[0].ID
	threads, err := f.database.AgentThreads(ctx, user, space, channel)
	if err != nil || len(threads) == 0 {
		t.Fatalf("main thread: %v", err)
	}
	thread := threads[0].ID
	session := testkit.NewDeviceSession(t, f.database, user, "Phone", hostTestPhone)
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.SetDeviceRemoteControl(ctx, user, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}
	rt := NewRealtimeService(f.database, "")
	host := &RealtimeClient{UserID: user, DeviceID: hostTestLaptop, host: true, eventPrefix: "host.", sessionClient: db.SessionClientHost, presenceRole: db.PresenceHost, Send: make(chan []byte, 64), Done: make(chan struct{})}
	phone := &RealtimeClient{UserID: user, DeviceID: hostTestPhone, sessionClient: db.SessionClientPhone, Send: make(chan []byte, 64), Done: make(chan struct{})}
	rt.Register(host)
	rt.Register(phone)
	rt.enterPresence(host)
	if _, _, err = f.database.SetDeviceReadiness(ctx, host.ConnectionID, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	defer rt.Unregister(host)
	defer rt.Unregister(phone)
	service := NewAgentThreadService(f.database, rt, nil)
	pattern := "/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}"
	path := "/spaces/" + space + "/conversations/" + channel + "/agent-threads/" + thread
	f.router.Post(pattern+"/messages", service.Messages())
	f.router.Get(pattern+"/messages", service.Messages())
	f.router.Post(pattern+"/queue/{entryID}/claim", service.Claim())
	f.router.Post(pattern+"/turns", service.Turns())
	f.router.Patch(pattern+"/turns/{messageID}", service.Turns())
	call := func(method, tail string, body any, status int) map[string]any {
		t.Helper()
		var headers []string
		if tail == "/messages" && method == "POST" {
			headers = []string{"Authorization", "DPoP " + session.Access, "DPoP", session.Key.Proof(method, path+tail, session.Access)}
		}
		rec := f.do(user, method, path+tail, body, headers...)
		if rec.Code != status {
			t.Fatalf("%s %s returned %d %s", method, tail, rec.Code, rec.Body.String())
		}
		var result map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	sent := call(http.MethodPost, "/messages", map[string]any{"host_only": true, "target_device_id": hostTestLaptop, "client_nonce": "msg_phone", "connection_id": "", "body": map[string]any{"v": 1, "text": "Check files"}}, 202)
	if sent["lease"] != false {
		t.Fatal("phone got lease")
	}
	id := sent["queued"].(map[string]any)["id"].(string)
	replay, err := f.database.SpaceEventsReplay(ctx, user, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range replay.Events {
		if event.EventType == "agent_thread.queue_next" {
			rt.BroadcastEvent(event.ID)
		}
	}
	event := hostTestFrameOf(t, host, "event")["event"].(map[string]any)
	payload := event["payload"].(map[string]any)
	if event["space_id"] != space || payload["host_only"] != true || payload["target_device_id"] != hostTestLaptop || payload["entry_id"] != id {
		t.Fatalf("wrong host event %v", event)
	}
	claimed := call("POST", "/queue/"+id+"/claim", map[string]any{"connection_id": host.ConnectionID}, 201)
	if claimed["lease"] != true {
		t.Fatal("host missing lease")
	}
	ask := map[string]any{"id": "a", "type": "approval_request", "requestId": "req", "prompt": "List files?", "status": "waiting"}
	msg := map[string]any{"content": ""}
	snapshot := map[string]any{"v": 2, "message": msg, "invocationId": "run", "items": []any{ask}, "liveSeq": 1, "done": false}
	turn := map[string]any{"connection_id": host.ConnectionID, "turn_nonce": "turn_phone", "reply_to": claimed["message"].(map[string]any)["id"], "body": snapshot, "done": false}
	saved := call("POST", "/turns", turn, 201)
	turnID := saved["message"].(map[string]any)["id"].(string)
	if saved["lease"] != true {
		t.Fatal("checkpoint released lease")
	}
	read := call("GET", "/messages?limit=1", nil, 200)
	if len(read["messages"].([]any)) != 1 || read["messages"].([]any)[0].(map[string]any)["id"] != turnID {
		t.Fatal("Hub did not load the checkpoint")
	}
	decision := map[string]any{"decision": "allow_once"}
	frame, _ := json.Marshal(map[string]any{"type": "agent_answer", "invocation_id": "run", "thread_id": thread, "request_id": "req", "decision": decision})
	rt.HandleClientMessage(phone, frame)
	answer := hostTestFrameOf(t, host, "agent_answer")
	if answer["by_user_id"] != user || answer["request_id"] != "req" || answer["decision"].(map[string]any)["decision"] != "allow_once" {
		t.Fatal("wrong approval")
	}
	if answer["decision_id"] == nil || answer["message_id"] != claimed["message"].(map[string]any)["id"] {
		t.Fatal("unbound answer")
	}
	ack, _ := json.Marshal(map[string]any{"type": "agent_answer_ack", "thread_id": thread, "message_id": answer["message_id"], "request_id": "req", "decision_id": answer["decision_id"]})
	rt.HandleClientMessage(host, ack)
	if status := hostTestFrameOf(t, phone, "agent_answer_status"); status["state"] != "answered" || status["decision"] != nil {
		t.Fatalf("unexpected acceptance: %v", status)
	}
	if status := hostTestFrameOf(t, phone, "agent_answer_status"); status["state"] != "delivered" {
		t.Fatalf("unexpected delivery: %v", status)
	}
	ask["answer"], ask["status"] = decision, "completed"
	snapshot["liveSeq"] = 2
	call("PATCH", "/turns/"+turnID, turn, 200)
	msg["content"] = "Done"
	snapshot["liveSeq"], snapshot["done"], turn["done"], turn["outcome"] = 3, true, true, "done"
	if call("PATCH", "/turns/"+turnID, turn, 200)["lease"] != false {
		t.Fatal("final lease still held")
	}
	transcript := call("GET", "/messages", nil, 200)["messages"].([]any)
	if len(transcript) != 2 {
		t.Fatalf("got %d messages", len(transcript))
	}
	raw, _ := json.Marshal(transcript)
	if !strings.Contains(string(raw), "Done") {
		t.Fatal("missing reply")
	}
}
