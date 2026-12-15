package db_test

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

func TestDirectPushChecksMembershipReadPositionAndPerSessionMutes(t *testing.T) {
	f := newPushFixture(t)
	f.register(t)
	ctx, d := t.Context(), f.database
	from, err := d.CreateUserWithUsername("friend_1", "companion@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.RequestFriend(ctx, f.user, from.Username); err != nil {
		t.Fatal(err)
	}
	if err = d.RespondFriend(ctx, from.ID, f.user, true); err != nil {
		t.Fatal(err)
	}
	c, err := d.CreateGlobalChat(ctx, f.user, db.GlobalChatInput{UserIDs: []string{from.ID}})
	if err != nil {
		t.Fatal(err)
	}
	notice, err := push.New(push.Direct, push.Fields{Space: "global", Channel: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	send := func(nonce string) int64 {
		t.Helper()
		message, err := d.SendGlobalMessage(ctx, from.ID, c.ID, db.GlobalMessageInput{ClientNonce: nonce, Body: "private message", Notice: notice})
		if err != nil {
			t.Fatal(err)
		}
		return message.Seq
	}
	assert := func(expected int) {
		t.Helper()
		due, err := d.ClaimDuePushes(ctx, 10)
		if err != nil || len(due) != expected {
			t.Fatalf("due %d wanted %d: %v", len(due), expected, err)
		}
		for _, p := range due {
			if p.UserID != f.user || !strings.Contains(string(p.Body), "space/global/c/"+c.ID) || strings.Contains(string(p.Body), "private message") {
				t.Fatal("incorrect direct audience or content")
			}
			if err = d.PushSent(ctx, p.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	send("one")
	if err = d.SetPushFilter(ctx, f.user, f.android, db.PushFilter{Spaces: "off"}); err != nil {
		t.Fatal(err)
	}
	assert(1)
	if err = d.SetPushFilter(ctx, f.user, f.iphone, db.PushFilter{Spaces: "all", Muted: []string{"global/" + c.ID}}); err != nil {
		t.Fatal(err)
	}
	send("two")
	assert(0)
	if err = d.SetPushFilter(ctx, f.user, f.iphone, db.PushFilter{Spaces: "all"}); err != nil {
		t.Fatal(err)
	}
	if err = d.GlobalRead(ctx, f.user, c.ID, send("three")); err != nil {
		t.Fatal(err)
	}
	assert(0)
	send("four")
	if err = d.Block(ctx, f.user, from.ID); err != nil {
		t.Fatal(err)
	}
	assert(0)
}

func TestPersonalPushRechecksOwnershipBeforeDelivery(t *testing.T) {
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	f := newPushFixture(t)
	f.register(t)
	ctx, d := t.Context(), f.database
	a, err := d.SavePersonalAgent(ctx, f.user, "", db.PersonalAgentInput{Name: "Scout", Engine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := d.CreateUserWithUsername("outsider_1", "outsider@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.SavePersonalAgent(ctx, outsider.ID, "", db.PersonalAgentInput{Name: "Private", Engine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []db.PersonalAgent{a, b} {
		n, err := push.New(push.TurnFinished, push.Fields{Space: agent.DomainID, Channel: agent.ID, Thread: agent.ThreadID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.EnqueuePush(ctx, f.user, "", n); err != nil {
			t.Fatal(err)
		}
	}
	due, err := d.ClaimDuePushes(ctx, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("got %d pushes: %v", len(due), err)
	}
	for _, p := range due {
		if !strings.Contains(string(p.Body), a.ThreadID) {
			t.Fatal("received another user's personal result")
		}
	}
}
