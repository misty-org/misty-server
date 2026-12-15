package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestPersonalAgentIsolationAndAuthenticatedHost(t *testing.T) {
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	f := newAgentThreadFixture(t)
	ctx, d, user := f.ctx, f.database, f.bob.ID
	in := PersonalAgentInput{Portrait: "pip", Name: "Scout", Instructions: "Never publish this", Engine: "claude"}
	a, err := d.SavePersonalAgent(ctx, user, "", in)
	if err != nil {
		t.Fatal(err)
	}
	if a.ThreadID == "" || a.Revision != 1 || a.Instructions != in.Instructions || !a.CanRun {
		t.Fatalf("personal %+v", a)
	}
	if count(t, d, `SELECT count(*) FROM spaces WHERE id=$1`, a.DomainID) != 0 || count(t, d, `SELECT count(*) FROM space_conversations WHERE id=$1`, a.ID) != 0 {
		t.Fatal("personal chat created a Space or conversation")
	}
	if others, err := d.PersonalAgents(ctx, f.alice.ID); err != nil || len(others) != 0 {
		t.Fatalf("another user saw %+v %v", others, err)
	}
	if _, err := d.AgentThreadMessages(ctx, f.alice.ID, a.DomainID, a.ID, a.ThreadID, 0, 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("messages exposed: %v", err)
	}
	if _, err := d.AgentThreadMessages(ctx, user, f.space.ID, a.ID, a.ThreadID, 0, 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("domain substitution: %v", err)
	}
	if rows, err := d.AgentThreads(ctx, user, a.DomainID, a.ID); err != nil || len(rows) != 1 || !rows[0].EnvironmentEnabled || rows[0].EnvironmentRevision != 1 {
		t.Fatalf("summary %+v %v", rows, err)
	}
	device := "dev_0b6f4f3e-8a35-4c55-9a62-5c8b7e2a1d90"
	if _, err = d.HelloAccountDevice(ctx, user, "", AccountDevice{ID: device, Name: "Studio", Platform: "macos"}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.SetDeviceRemoteControl(ctx, user, device, true); err != nil {
		t.Fatal(err)
	}
	if _, err = d.EnterDevicePresence(ctx, user, device, "i.host", PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.SetDeviceReadiness(ctx, "i.host", user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	conns := fakeAgentConnections{"i.host": user}
	send := AgentSend{Body: bodyFor("hi"), ClientNonce: "m", ConnectionID: "i.host", HostOnly: true, Target: device, EnvironmentRevision: 1}
	sent, err := d.SendAgentThreadMessage(ctx, user, a.DomainID, a.ID, a.ThreadID, send, conns)
	if err != nil || sent.Queued == nil {
		t.Fatalf("queue %v", err)
	}
	if n, err := d.AnnounceTargetedQueueHeads(ctx, user, device, conns); err != nil || n != 1 {
		t.Fatalf("reconnect %d %v", n, err)
	}
	c := AgentClaim{ConnectionID: "i.host", DeviceID: device, EnvironmentSchema: 1}
	claimed, err := d.ClaimAgentQueueEntry(ctx, user, a.DomainID, a.ID, a.ThreadID, sent.Queued.ID, c, conns)
	if err != nil {
		t.Fatal(err)
	}
	req := AgentEnvironmentRequest{Scope: claimed.SessionScope, ConnectionID: c.ConnectionID, DeviceID: c.DeviceID, MessageID: claimed.Message.ID}
	snap, err := d.ResolveThreadEnvironment(ctx, user, a.DomainID, a.ID, a.ThreadID, req)
	if err != nil || snap.Instructions != in.Instructions || snap.ActorID != user || snap.Engine != "claude" || len(snap.Bindings) > 0 {
		t.Fatalf("resolve %+v %v", snap, err)
	}
	if viewers, err := d.AgentRunReaders(ctx, user, "i.host", a.ThreadID); err != nil || len(viewers) != 1 || viewers[0] != user {
		t.Fatalf("viewers %v %v", viewers, err)
	}
	waiting := AgentTurn{Body: []byte(`{"v":2,"invocationId":"personal","items":[{"type":"approval_request","requestId":"pending","status":"waiting","prompt":"Proceed?"}]}`), TurnNonce: "response", ReplyTo: req.MessageID, ConnectionID: "i.host"}
	turn, _, err := d.PostAgentTurn(ctx, user, a.DomainID, a.ID, a.ThreadID, waiting)
	if err != nil {
		t.Fatal(err)
	}
	checkFeed := func(who, filter, kind string) {
		t.Helper()
		page, err := d.Activity(ctx, who, filter, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if kind == "" {
			if len(page.Items) != 0 {
				t.Fatalf("unexpected feed %+v", page.Items)
			}
			return
		}
		if len(page.Items) != 1 || page.Items[0].SpaceID != a.DomainID || page.Items[0].ChannelID != a.ID || page.Items[0].Seq != turn.Seq || page.Items[0].Kind != kind || page.Items[0].AgentPortrait != "pip" || len(page.UnreadMessages) != 0 {
			t.Fatalf("wrong feed %+v", page)
		}
	}
	checkFeed(user, "needs_you", "approval")
	checkFeed(f.alice.ID, "all", "")
	waiting.Body, waiting.Done = bodyFor("OK"), true
	if _, released, err := d.UpdateAgentTurn(ctx, user, a.DomainID, a.ID, a.ThreadID, turn.ID, waiting); err != nil || !released {
		t.Fatalf("complete turn %v", err)
	}
	checkFeed(user, "all", "result")
	checkFeed(f.alice.ID, "all", "")
	if history, err := d.AgentThreadMessages(ctx, user, a.DomainID, a.ID, a.ThreadID, 0, 0); err != nil || len(history) != 2 {
		t.Fatalf("history %+v %v", history, err)
	}
	send.ClientNonce = "next"
	next, err := d.SendAgentThreadMessage(ctx, user, a.DomainID, a.ID, a.ThreadID, send, conns)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.ClaimAgentQueueEntry(ctx, user, a.DomainID, a.ID, a.ThreadID, next.Queued.ID, c, conns)
	if err != nil {
		t.Fatal(err)
	}
	waiting.Body = []byte(`{"v":2,"invocationId":"personal-two","items":[{"type":"approval_request","requestId":"pending","status":"waiting","prompt":"Proceed?"}]}`)
	waiting.ReplyTo, waiting.TurnNonce, waiting.Done = second.Message.ID, "response-2", false
	turn, _, err = d.PostAgentTurn(ctx, user, a.DomainID, a.ID, a.ThreadID, waiting)
	if err != nil {
		t.Fatal(err)
	}
	checkFeed(user, "needs_you", "approval")
	for _, on := range []bool{false, true} {
		if _, err = d.SetDeviceRemoteControl(ctx, user, device, on); err != nil {
			t.Fatal(err)
		}
		if _, err = d.AnswerAgentRequest(ctx, user, a.ThreadID); err == nil {
			t.Fatal("revoked request reactivated")
		}
		if _, err = d.AgentRunReaders(ctx, user, c.ConnectionID, a.ThreadID); err == nil {
			t.Fatal("revoked stream reactivated")
		}
		checkFeed(user, "needs_you", "")
	}
}

func TestAgentPublicationNeedsTwoApprovalsAndCopiesOnlyReviewedDefinition(t *testing.T) {
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "1")
	f := newAgentThreadFixture(t)
	ctx, d, user, admin, space := f.ctx, f.database, f.bob.ID, f.alice.ID, f.space.ID
	private := PersonalAgentInput{Portrait: "pip", Name: "Private Scout", Instructions: "PRIVATE", Engine: "claude"}
	a, err := d.SavePersonalAgent(ctx, user, "", private)
	if err != nil {
		t.Fatal(err)
	}
	if a.Portrait != "pip" {
		t.Fatalf("personal portrait %q", a.Portrait)
	}
	invalid := private
	invalid.Portrait = "private/path.png"
	if _, err = d.SavePersonalAgent(ctx, user, "", invalid); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("invalid portrait %v", err)
	}
	if copy, err := d.PublishAgent(ctx, user, a.ID, PublishAgentInput{Name: "Scout", Revision: 1}); err != nil || copy.Portrait != "" {
		t.Fatalf("unexpected private copy %q %v", copy.Portrait, err)
	}
	pub, err := d.PublishAgent(ctx, user, a.ID, PublishAgentInput{Portrait: "scout", Name: "Scout", Instructions: "Public text", Revision: a.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if preview, err := d.AgentPublications(ctx, admin, pub.ID); err != nil || len(preview) != 1 || preview[0].Portrait != "scout" || preview[0].AgentID != "" || preview[0].Instructions != "Public text" {
		t.Fatalf("preview %+v %v", preview, err)
	}
	start := InstallAgentInput{PublicationID: pub.ID, Revision: pub.Revision}
	if _, err = d.InstallAgent(ctx, f.carol.ID, space, "", start); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("non-manager installed: %v", err)
	}
	ask, err := d.InstallAgent(ctx, admin, space, "", start)
	if err != nil || ask.Portrait != "scout" || ask.State != "pending" || !ask.SpaceApproved || ask.OwnerApproved || ask.AgentID != "" {
		t.Fatalf("destination request %+v %v", ask, err)
	}
	if seen, err := d.AgentInstallations(ctx, user, ""); err != nil || len(seen) != 1 || !seen[0].CanApprove {
		t.Fatalf("owner consent %+v %v", seen, err)
	}
	yes := true
	approve := InstallAgentInput{Revision: 2, Approve: &yes}
	if _, err = d.InstallAgent(ctx, user, space, ask.ID, approve); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("other revision: %v", err)
	}
	approve.Revision = 1
	if _, err = d.InstallAgent(ctx, f.carol.ID, space, ask.ID, approve); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("other user signed: %v", err)
	}
	installed, err := d.InstallAgent(ctx, user, space, ask.ID, approve)
	if err != nil || installed.State != "installed" || installed.AgentID == "" || installed.AgentID == a.ID {
		t.Fatalf("installed %+v %v", installed, err)
	}
	if _, err = d.InstallAgent(ctx, user, space, ask.ID, approve); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("duplicate install: %v", err)
	}
	private.Revision, private.Instructions, private.Portrait = 1, "Changed", ""
	if _, err = d.SavePersonalAgent(ctx, user, a.ID, private); err != nil {
		t.Fatal(err)
	}
	if list, err := d.PersonalAgents(ctx, user); err != nil || len(list) != 1 || list[0].Portrait != "" {
		t.Fatalf("updated %v", err)
	}
	if err = d.LeaveSpace(ctx, user, space); err != nil {
		t.Fatal(err)
	}
	items, err := d.SpaceAgents(ctx, admin, space)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range items {
		if agent.AgentID == installed.AgentID {
			var avatar map[string]string
			if err = json.Unmarshal(agent.Avatar, &avatar); err != nil || avatar["portrait"] != "scout" || len(avatar) != 1 {
				t.Fatalf("installed avatar %s %v", agent.Avatar, err)
			}
			if agent.OwnerKind != "space" || agent.OwnerUserID != "" || agent.AgentName != "Scout" || agent.Instructions != "Public text" || len(agent.Connectors) > 0 {
				t.Fatalf("copy contaminated: %+v", agent)
			}
			return
		}
	}
	t.Fatal("installation disappeared after departure")
}

func TestSpaceAgentCreatorRemovalRetainsThreadsAndRevokesRun(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, admin, space, channel, thread := f.ctx, f.database, f.bob.ID, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	if _, err := d.PutSpaceAgent(ctx, user, space, bobAgentID, SpaceAgentDefinition{Name: "Mine", EngineID: "claude", Revision: 1}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("creator edit: %v", err)
	}
	if err := d.RemoveSpaceAgent(ctx, user, space, bobAgentID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("creator delete: %v", err)
	}
	sent := f.send(t, f.bob, thread, "start", "i.bob", fakeAgentConnections{"i.bob": user})
	if err := d.RemoveSpaceMember(ctx, admin, space, user); err != nil {
		t.Fatal(err)
	}
	if count(t, d, `SELECT count(*) FROM space_agent_leases WHERE thread_id=$1`, thread) != 0 {
		t.Fatal("live lease after removal")
	}
	if _, err := d.AgentThreadMessages(ctx, user, space, channel, thread, 0, 0); err == nil {
		t.Fatal("ex-member sees messages")
	}
	assertHistory := func() {
		rows, err := d.AgentThreadMessages(ctx, admin, space, channel, thread, 0, 0)
		if err != nil || len(rows) != 1 || rows[0].ID != sent.Message.ID {
			t.Fatalf("history %+v %v", rows, err)
		}
	}
	assertHistory()
	if count(t, d, `SELECT count(*) FROM space_conversations WHERE id=$1 AND agent_id=$2`, channel, bobAgentID) != 1 {
		t.Fatal("channel detached on departure")
	}
	if err := d.RemoveSpaceAgent(ctx, admin, space, bobAgentID); err != nil {
		t.Fatal(err)
	}
	assertHistory()
	if _, err := d.SendAgentThreadMessage(ctx, admin, space, channel, thread, AgentSend{Body: bodyFor("no"), ClientNonce: "new"}, nil); err == nil {
		t.Fatal("runnable after removal")
	}
}
