// T3 QueuedRunsControl.tsx, 3230a8a3 (MIT © 2026 T3 Tools Inc.).
package api

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestQueueSteerOnlyReviewedPrivateLocalHead(t *testing.T) {
	f := newSpaceRouteFixture(t)
	ctx := t.Context()
	user, space := f.owner, f.space.ID
	rooms, err := f.database.SpaceConversations(ctx, user, space)
	if err != nil || len(rooms) == 0 || rooms[0].AgentID == nil {
		t.Fatalf("channel: %v", err)
	}
	room, _, err := f.database.CreateSpaceChannel(ctx, user, space, db.NewSpaceChannel{Title: "Local support", Kind: "agent", Audience: "single", AgentID: *rooms[0].AgentID})
	if err != nil {
		t.Fatal(err)
	}
	channel := room.ID
	created, err := f.database.CreateAgentThread(ctx, user, space, channel, db.AgentThreadInput{Open: true})
	if err != nil {
		t.Fatal(err)
	}
	thread := created.ID
	if _, err = f.database.HelloAccountDevice(ctx, user, "", db.AccountDevice{ID: hostTestLaptop, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	laptop := testkit.NewDeviceSession(t, f.database, user, "Desktop", hostTestLaptop)
	other := testkit.NewDeviceSession(t, f.database, user, "Phone", hostTestPhone)
	stranger := testkit.NewDeviceSession(t, f.database, f.stranger, "Stranger", hostTestPhone)
	rt := NewRealtimeService(f.database, "")
	client := &RealtimeClient{UserID: user, DeviceID: hostTestLaptop, sessionClient: db.SessionClientDesktop, presenceRole: db.PresenceApp, Send: make(chan []byte, 64), Done: make(chan struct{})}
	rt.Register(client)
	rt.enterPresence(client)
	defer rt.Unregister(client)
	service := NewAgentThreadService(f.database, rt, nil)
	pattern := "/spaces/{spaceID}/conversations/{conversationID}/agent-threads/{threadID}/queue/{entryID}"
	f.router.Post(pattern+"/steer", service.TakeQueuedSteering())
	f.router.Post(pattern+"/claim", service.Claim())
	send := func(nonce, target string) db.AgentSent {
		sent, err := f.database.SendAgentThreadMessage(ctx, user, space, channel, thread, db.AgentSend{ClientNonce: nonce, SenderDevice: target, Target: target, ConnectionID: client.ConnectionID, Body: json.RawMessage(`{"v":1,"text":"Check the header"}`)}, rt)
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	first := send("msg_first", hostTestLaptop)
	head, next := send("msg_second", hostTestLaptop).Queued, send("msg_third", hostTestPhone).Queued
	if !first.Lease || first.Message == nil || head == nil || next == nil {
		t.Fatal("expected one lease and two queued prompts")
	}
	makeHold := func(entry *db.AgentQueueEntry) db.AgentQueueSteer {
		stamp := db.AgentQueueEdit{EditID: uuid.NewString(), ExpectedRevision: entry.Revision}
		status, err := f.database.AgentQueueEditHold(ctx, user, space, channel, thread, entry.ID, "acquire", stamp)
		if err != nil || status != "held" {
			t.Fatalf("hold %s %v", status, err)
		}
		return db.AgentQueueSteer{AgentQueueEdit: stamp, MessageID: first.Message.ID, ConnectionID: client.ConnectionID}
	}
	if !head.Pinned || head.Target != nil || !next.Pinned || next.Target != nil {
		t.Fatal("expected normalized self pins")
	}
	input, tail := makeHold(head), makeHold(next)
	path := func(id string) string {
		return "/spaces/" + space + "/conversations/" + channel + "/agent-threads/" + thread + "/queue/" + id
	}
	call := func(session testkit.BoundSession, url string, body any) int {
		return f.do(user, "POST", url, body, "Authorization", "DPoP "+session.Access, "DPoP", session.Key.Proof("POST", url, session.Access)).Code
	}
	endpoint := path(head.ID) + "/steer"
	refused := func(code int) {
		if code < 400 || code >= 500 {
			t.Fatalf("wanted refusal, got %d", code)
		}
	}
	refused(call(laptop, path(next.ID)+"/steer", tail))
	refused(call(other, endpoint, input))
	refused(call(stranger, endpoint, input))
	for _, modify := range []func(*db.AgentQueueSteer){
		func(x *db.AgentQueueSteer) { x.EditID = uuid.NewString() },
		func(x *db.AgentQueueSteer) { x.ExpectedRevision = next.Revision },
		func(x *db.AgentQueueSteer) { x.MessageID = "agent_message_other" },
		func(x *db.AgentQueueSteer) { x.ConnectionID = "a.different" },
		func(x *db.AgentQueueSteer) { x.AgentQueueEdit = db.AgentQueueEdit{} },
	} {
		invalid := input
		modify(&invalid)
		refused(call(laptop, endpoint, invalid))
	}
	if entries, err := f.database.AgentThreadQueue(ctx, user, space, channel, thread); err != nil || len(entries) != 2 {
		t.Fatalf("lost queue on denied steering: %v", err)
	}
	// Competing claims and retries cannot consume either the edit or its successor.
	results := make(chan int, 3)
	go func() {
		results <- call(laptop, path(head.ID)+"/claim", map[string]any{"connection_id": client.ConnectionID, "expected_revision": head.Revision})
	}()
	for i := 0; i < 2; i++ {
		go func() { results <- call(laptop, endpoint, input) }()
	}
	successes := 0
	for i := 0; i < 3; i++ {
		code := <-results
		if code == 200 {
			successes++
		} else {
			refused(code)
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one accepted handoff, got %d", successes)
	}
	if entries, err := f.database.AgentThreadQueue(ctx, user, space, channel, thread); err != nil || len(entries) != 1 || entries[0].ID != next.ID {
		t.Fatalf("invalid successor: %v", err)
	}
	messages, err := f.database.AgentThreadMessages(ctx, user, space, channel, thread, 0, 10)
	if err != nil || len(messages) != 2 {
		t.Fatalf("expected prompt plus recovery note, got %d %v", len(messages), err)
	}
	found := false
	for _, m := range messages {
		if m.Kind == "comment" && m.ClientNonce == head.ClientNonce && string(m.Body) == string(head.Body) {
			found = true
		}
	}
	if !found {
		t.Fatal("missing original note")
	}
	if replay := send(head.ClientNonce, hostTestLaptop); replay.Lease || replay.Queued != nil || replay.Message == nil || replay.Message.Kind != "comment" {
		t.Fatal("replayed steering started a new turn")
	}
	// The next head normalizes to a nil target too, but a different
	// device sent the pin. It must remain queued on a live turn.
	refused(call(laptop, path(next.ID)+"/steer", tail))
	if _, _, err := f.database.ControlAgentRun(ctx, user, thread, first.Message.ID, true); err != nil {
		t.Fatal(err)
	}
	refused(call(laptop, path(next.ID)+"/steer", tail))
	if ok, err := f.database.ReleaseAgentLease(ctx, thread, client.ConnectionID); err != nil || !ok {
		t.Fatalf("release: %v", err)
	}
	refused(call(laptop, path(next.ID)+"/steer", tail))
	rt.dropAgentLease(client.ConnectionID, thread)
}
