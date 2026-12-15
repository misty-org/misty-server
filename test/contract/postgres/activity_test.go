package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestActivityRespectsReadMarkersPagesAndAccess(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, s := f.ctx, f.database, f.space.ID
	c, err := d.CreateSpaceConversation(ctx, f.alice.ID, s, "launch", nil)
	if err != nil {
		t.Fatal(err)
	}
	say := func(user, reply string, content MessageSpan) *SpaceMessage {
		t.Helper()
		m, _, err := d.CreateSpaceConversationMessageWithReferencesAndClientNonce(ctx, user, s, c.ID, []MessageSpan{content}, nil, nil, reply, "")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	root := say(f.alice.ID, "", MessageSpan{Type: "text", Text: "how is the poster?"})
	mention := say(f.bob.ID, root.ID, MessageSpan{Type: "mention", UserID: f.alice.ID, Label: "Maya"})
	reply := say(f.bob.ID, root.ID, MessageSpan{Type: "text", Text: "looks great"})
	page := func(u, filter, after string) ActivityPage {
		t.Helper()
		got, err := d.Activity(ctx, u, filter, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := page(f.alice.ID, "", "")
	if len(first.Items) != 1 || first.Next == "" || first.Items[0].MessageID != reply.ID || first.Items[0].Kind != "reply" || first.Items[0].ActorID != f.bob.ID || first.Items[0].Preview != "looks great" || first.UnreadMessages[s][c.ID] != 2 {
		t.Fatalf("first: %+v", first)
	}
	second := page(f.alice.ID, "", first.Next)
	if len(second.Items) != 1 || second.Next != "" || second.Items[0].MessageID != mention.ID || second.Items[0].Kind != "mention" {
		t.Fatalf("next: %+v", second)
	}
	if result := page(f.alice.ID, "mentions", ""); len(result.Items) != 1 || result.Items[0].ID != second.Items[0].ID {
		t.Fatalf("filter: %+v", result)
	}
	if err = d.MarkSpaceConversationRead(ctx, f.alice.ID, s, c.ID, reply.Seq); err != nil {
		t.Fatal(err)
	}
	if result := page(f.alice.ID, "", ""); result.UnreadMessages[s][c.ID] != 0 || result.Items[0].Unread {
		t.Fatalf("marked read: %+v", result)
	}
	if result := page(f.outsider(t).ID, "", ""); len(result.Items) != 0 || len(result.UnreadMessages) != 0 {
		t.Fatalf("leaked %+v", result)
	}
	if err = d.Block(ctx, f.alice.ID, f.bob.ID); err != nil {
		t.Fatal(err)
	}
	if result := page(f.alice.ID, "", ""); len(result.Items) != 0 {
		t.Fatalf("blocked: %+v", result)
	}
	if _, err = d.Activity(ctx, f.alice.ID, "all", "invalid", 10); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal(err)
	}
}

func TestActivityRunIsActionableOnlyForInitiator(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, s, c, id := f.ctx, f.database, f.space.ID, f.channel.ID, f.main.ID
	sent := f.send(t, f.bob, id, "go", "i.bob", fakeAgentConnections{"i.bob": f.bob.ID})
	turn := AgentTurn{Body: json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":""},"items":[{"type":"approval_request","status":"waiting","requestId":"q","answer":null,"prompt":"Run?"}],"liveSeq":1,"done":false}`), TurnNonce: "turn", ConnectionID: "i.bob", ReplyTo: sent.Message.ID}
	stored, _, err := d.PostAgentTurn(ctx, f.bob.ID, s, c, id, turn)
	if err != nil {
		t.Fatal(err)
	}
	get := func(user, filter string) []ActivityItem {
		t.Helper()
		page, err := d.Activity(ctx, user, filter, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	if a := get(f.bob.ID, "needs_you"); len(a) != 1 || a[0].Kind != "approval" || a[0].MessageID != stored.ID || a[0].AgentName == "" || a[0].Preview != "" || !a[0].NeedsYou {
		t.Fatalf("pending %+v", a)
	}
	if a := get(f.alice.ID, "needs_you"); len(a) != 0 {
		t.Fatalf("admin saw action %+v", a)
	}
	turn.Done = true
	turn.Body = json.RawMessage(`{"v":2,"invocationId":"run","message":{"content":"Done"},"items":[],"liveSeq":2,"done":true}`)
	if _, _, err := d.UpdateAgentTurn(ctx, f.bob.ID, s, c, id, stored.ID, turn); err != nil {
		t.Fatal(err)
	}
	if a := get(f.bob.ID, "needs_you"); len(a) != 0 {
		t.Fatalf("stale action %+v", a)
	}
	if a := get(f.alice.ID, "all"); len(a) != 1 || a[0].Kind != "result" || a[0].MessageID != stored.ID || a[0].AgentName == "" || a[0].Preview != "" || !a[0].Unread {
		t.Fatalf("result %+v", a)
	}
}

func TestActivityInvitesRespectDestinationAndDecline(t *testing.T) {
	d := openTestDatabase(t)
	users := newPeople(t, d, "activity_invites", 3)
	ctx := t.Context()
	space := createTestSpace(t, d, ctx, users[0].ID, "Rooftop")
	invite, err := d.InviteToSpaceWithToken(ctx, users[0].ID, space.ID, users[1].Email, "invite-activity")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{0, 1, 0} {
		page, err := d.Activity(ctx, users[i].ID, "needs_you", "", 0)
		if err != nil || len(page.Items) != want || page.Invitations != want {
			t.Fatalf("member %d: %+v, %v", i, page, err)
		}
		if want == 1 && page.Items[0].InvitationID != invite.ID {
			t.Fatalf("wrong invitation: %+v", page.Items)
		}
	}
	if _, err := d.RespondToSpaceInvite(ctx, users[1].ID, invite.ID, false); err != nil {
		t.Fatal(err)
	}
	page, err := d.Activity(ctx, users[1].ID, "all", "", 0)
	if err != nil || len(page.Items) != 0 || page.Invitations != 0 {
		t.Fatalf("stale: %+v %v", page, err)
	}
}

func TestActivityGeneralReadAndRevocation(t *testing.T) {
	f := newRolesFixture(t, "activity-everyone")
	d, ctx, space := f.database, f.ctx, f.space.ID
	root, _, err := d.CreateSpaceMessageWithReferencesAndClientNonce(ctx, f.crew.ID, space, plainSpans("hello"), nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = d.CreateSpaceMessageWithReferencesAndClientNonce(ctx, f.owner.ID, space, []MessageSpan{{Type: "mention", UserID: f.crew.ID, Label: "Maya"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	reply, _, err := d.CreateSpaceMessageWithReferencesAndClientNonce(ctx, f.owner.ID, space, plainSpans("reply"), nil, nil, root.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	feed := func() ActivityPage {
		p, err := d.Activity(ctx, f.crew.ID, "all", "", 20)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := feed(); len(p.Items) != 2 || p.Items[0].ChannelID != "" || p.Items[0].Kind != "reply" || p.Items[0].Preview != "reply" || p.Items[1].Kind != "mention" || p.UnreadMessages[space][""] != 2 {
		t.Fatalf("missing general message %+v", p)
	}
	if err = d.MarkSpaceRead(ctx, f.crew.ID, space, reply.Seq); err != nil {
		t.Fatal(err)
	}
	if p := feed(); len(p.Items) != 2 || p.Items[0].Unread || len(p.UnreadMessages) != 0 {
		t.Fatalf("stale general read %+v", p)
	}
	f.withoutEveryone(t, PermissionMessagesRead)
	if p := feed(); len(p.Items) != 0 {
		t.Fatalf("visible after read revoked %+v", p)
	}
}
