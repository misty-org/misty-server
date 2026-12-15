package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestPhoneAgentRunSurvivesDesktopClosing(t *testing.T) {
	t.Run("already closed", func(t *testing.T) { checkPhoneRun(t, false) })
	t.Run("closes during the run", func(t *testing.T) { checkPhoneRun(t, true) })
}

func checkPhoneRun(t *testing.T, desktop bool) {
	f := newAgentThreadFixture(t)
	ctx, database, user, space, channel, thread := f.ctx, f.database, f.bob.ID, f.space.ID, f.channel.ID, f.main.ID
	host, other := testDevice(2), testDevice(1)
	conns := fakeAgentConnections{"i.host": user, "i.desktop": user, "i.other": user, "i.phone": user}
	for _, d := range []AccountDevice{other, host} {
		if _, err := database.HelloAccountDevice(ctx, user, "", d); err != nil {
			t.Fatal(err)
		}
		if _, err := database.SetDeviceRemoteControl(ctx, user, d.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	for conn, d := range map[string]string{"i.host": host.ID, "i.other": other.ID, "i.desktop": host.ID} {
		role := PresenceHost
		if conn == "i.desktop" {
			role = PresenceApp
		}
		if _, err := database.EnterDevicePresence(ctx, user, d, conn, role); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := database.SetDeviceReadiness(ctx, "i.host", user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	closeDesktop := func() {
		delete(conns, "i.desktop")
		if _, _, err := database.LeaveDevicePresence(ctx, "i.desktop"); err != nil {
			t.Fatal(err)
		}
	}
	if !desktop {
		closeDesktop()
	}
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	hash := security.HashToken(sid)
	if err := database.CreateBoundSession(ctx, NewSession{SessionHash: hash, RefreshHash: security.HashToken(sid + "r"), UserID: user, JKT: testkit.NewProofKey().Thumbprint(), Name: "Phone", Client: SessionClientPhone, Platform: "ios", Expires: time.Now().Add(time.Hour)}, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetPushTarget(ctx, user, hash, PushTarget{Kind: PushKindAPNs, Environment: "sandbox", Token: strings.Repeat("ab", 32)}); err != nil {
		t.Fatal(err)
	}
	send := AgentSend{Body: bodyFor("Check the working folder"), ClientNonce: "phone-1", HostOnly: true, SenderDevice: testDevice(3).ID, Target: host.ID, ConnectionID: "i.phone"}
	first, err := database.SendAgentThreadMessage(ctx, user, space, channel, thread, send, conns)
	if err != nil || first.Lease || first.Queued == nil || !first.Queued.HostOnly || !first.Queued.Pinned || *first.Queued.Target != host.ID {
		t.Fatalf("phone dispatch %+v, %v", first, err)
	}
	retry, err := database.SendAgentThreadMessage(ctx, user, space, channel, thread, send, conns)
	if err != nil || retry.Queued == nil || retry.Queued.ID != first.Queued.ID {
		t.Fatalf("retry %+v, %v", retry, err)
	}
	claim := func(conn string) (AgentSent, error) {
		return database.ClaimAgentQueueEntry(ctx, user, space, channel, thread, first.Queued.ID, AgentClaim{ConnectionID: conn}, conns)
	}
	for _, id := range []string{"i.desktop", "i.other", "i.phone"} {
		if id == "i.desktop" && !desktop {
			continue
		}
		if _, err := claim(id); !errors.Is(err, ErrAgentOtherDevice) {
			t.Fatalf("%s claimed a pinned host run: %v", id, err)
		}
	}
	if _, err := database.SetDeviceRemoteControl(ctx, user, host.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := claim("i.host"); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("disabled computer could claim pending turn: %v", err)
	}
	if _, err := database.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	held, err := claim("i.host")
	if err != nil || !held.Lease || held.Message == nil {
		t.Fatalf("host claim %+v, %v", held, err)
	}
	if desktop {
		closeDesktop()
	}
	notice, err := push.New(push.TurnWaiting, push.Fields{Space: space, Channel: channel, Thread: thread})
	if err != nil {
		t.Fatal(err)
	}
	turn := AgentTurn{Body: json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":""},"items":[{"type":"approval_request","status":"waiting","requestId":"req-1","answer":null,"prompt":"List files?"}],"liveSeq":5,"done":false}`), WaitingNotice: notice, TurnNonce: "turn-1", ConnectionID: "i.host", ReplyTo: held.Message.ID}
	stored, released, err := database.PostAgentTurn(ctx, user, space, channel, thread, turn)
	if err != nil || released {
		t.Fatalf("checkpoint released=%v err=%v", released, err)
	}
	due, err := database.ClaimDuePushes(ctx, 10)
	if err != nil || len(due) != 1 || due[0].UserID != user || due[0].Code != "turn.waiting" {
		t.Fatalf("waiting notice count %d, %v", len(due), err)
	}
	var payload struct{ Route string }
	if err := json.Unmarshal(due[0].Body, &payload); err != nil || payload.Route != "space/"+space+"/c/"+channel+"/t/"+thread {
		t.Fatalf("notification route %q, %v", payload.Route, err)
	}
	if desktop {
		if err := database.PushSent(ctx, due[0].ID); err != nil {
			t.Fatal(err)
		}
	} else if err := database.PushRetry(ctx, due[0].ID, 0); err != nil {
		t.Fatal(err)
	}
	page, err := database.SpaceAgentThreads(ctx, user, space, "", 0)
	row := indexed(page, thread)
	if err != nil || row == nil || !row.CanApprove || row.RunState == nil || *row.RunState != AgentRunApproval {
		t.Fatalf("hub %+v, %v", row, err)
	}
	messages, err := database.AgentThreadMessages(ctx, user, space, channel, thread, 0, 1)
	if err != nil || len(messages) != 1 || string(messages[0].Body) != string(turn.Body) {
		t.Fatalf("cold phone did not recover approval: %v", err)
	}
	if seq, err := database.MarkAgentThreadRead(ctx, user, space, channel, thread, stored.Seq); err != nil || seq != stored.Seq-1 || row.CompletedSeq != seq {
		t.Fatalf("partial turn consumed final result: seq=%d index=%d error=%v", seq, row.CompletedSeq, err)
	}
	target, err := database.AnswerAgentRequest(ctx, user, thread)
	if err != nil || target != "i.host" {
		t.Fatalf("answer went to %s, %v", target, err)
	}
	turn.Body = json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":""},"items":[{"type":"approval_request","requestId":"req-1","status":"completed","answer":{"decision":"allow_once"}}],"liveSeq":6,"done":false}`)
	if _, released, err := database.UpdateAgentTurn(ctx, user, space, channel, thread, stored.ID, turn); err != nil || released {
		t.Fatalf("answer released=%v err=%v", released, err)
	}
	page, err = database.SpaceAgentThreads(ctx, user, space, "", 0)
	row = indexed(page, thread)
	if err != nil || row == nil || row.RunState == nil || *row.RunState != AgentRunWorking {
		t.Fatal("approval remained after answering")
	}
	if count(t, database, "SELECT count(*) FROM push_outbox WHERE code='turn.waiting' AND collapse=$1", notice.PushCollapse()) != 0 {
		t.Fatal("resolved approval left a pending notification retry")
	}
	if due, err := database.ClaimDuePushes(ctx, 10); err != nil || len(due) > 0 {
		t.Fatalf("stale waiting notice after answer: %d %v", len(due), err)
	}
	turn.Done = true
	turn.Body = json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":"Done"},"items":[],"liveSeq":7,"done":true}`)
	if _, released, err := database.UpdateAgentTurn(ctx, user, space, channel, thread, stored.ID, turn); err != nil || !released {
		t.Fatalf("finish released=%v err=%v", released, err)
	}
	page, err = database.SpaceAgentThreads(ctx, user, space, "", 0)
	row = indexed(page, thread)
	if err != nil || row == nil || row.CompletedSeq != stored.Seq || row.ReadSeq >= row.CompletedSeq {
		t.Fatalf("completed result did not become unread: %+v %v", row, err)
	}
	if seq, err := database.MarkAgentThreadRead(ctx, user, space, channel, thread, stored.Seq); err != nil || seq != stored.Seq {
		t.Fatalf("could not acknowledge result: %d %v", seq, err)
	}
	for _, reader := range []string{user, f.alice.ID} {
		rows, err := database.AgentThreadMessages(ctx, reader, space, channel, thread, 0, 50)
		if err != nil || len(rows) != 2 {
			t.Fatalf("expected one prompt and one answer for %s: %d %v", reader, len(rows), err)
		}
	}
}
