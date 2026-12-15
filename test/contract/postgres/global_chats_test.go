package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestGlobalChatsFriendshipGroupHistoryBlockingAndJoinBoundaries(t *testing.T) {
	t.Setenv("MISTY_SOCIAL", "1")
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "1")
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	f := newArtifactsFixture(t, "global-chat")
	d, ctx := f.database, f.ctx
	sender, other, third, late := f.owner, f.crew, f.rest, f.stranger
	if _, err := d.CreateGlobalChat(ctx, sender.ID, GlobalChatInput{UserIDs: []string{other.ID}}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("nonfriend: %v", err)
	}
	for _, u := range []*User{other, third, late} {
		if err := d.RequestFriend(ctx, sender.ID, "@"+u.Username); err != nil {
			t.Fatal(err)
		}
		if err := d.RespondFriend(ctx, sender.ID, u.ID, true); err == nil {
			t.Fatal("requester self-accepted")
		}
		if list, err := d.Friends(ctx, u.ID); err != nil || len(list.Incoming) != 1 {
			t.Fatalf("incoming %+v %v", list, err)
		}
		if err := d.RespondFriend(ctx, u.ID, sender.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.LeaveSpace(ctx, other.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if friends, err := d.Friends(ctx, sender.ID); err != nil || len(friends.Friends) != 3 {
		t.Fatalf("friendships lost on exit %+v %v", friends, err)
	}
	one, err := d.CreateGlobalChat(ctx, sender.ID, GlobalChatInput{UserIDs: []string{other.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := d.CreateGlobalChat(ctx, other.ID, GlobalChatInput{UserIDs: []string{sender.ID}}); err != nil || again.ID != one.ID {
		t.Fatalf("direct not unique: %+v %v", again, err)
	}
	input := GlobalChatInput{UserIDs: []string{other.ID, third.ID}, Title: "Studio", ShareHistory: true}
	group, err := d.CreateGlobalChat(ctx, sender.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if group.Kind != "group" || len(group.Members) != 3 {
		t.Fatalf("group %+v", group)
	}
	a, err := d.SavePersonalArtifact(ctx, sender.ID, personalInput(newArtifactID(), 1, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	msg := GlobalMessageInput{ClientNonce: "a", Body: "early post", Attachments: []GlobalAttachmentInput{{ID: a.ID, Version: 1}}}
	if _, err = d.SendGlobalMessage(ctx, third.ID, group.ID, msg); err == nil {
		t.Fatal("member copied another's private file")
	}
	saved, err := d.SendGlobalMessage(ctx, sender.ID, group.ID, msg)
	if err != nil || len(saved.Attachments) != 1 {
		t.Fatalf("send %+v %v", saved, err)
	}
	if repeat, err := d.SendGlobalMessage(ctx, sender.ID, group.ID, msg); err != nil || saved.ID != repeat.ID {
		t.Fatalf("retry %+v %v", repeat, err)
	}
	if _, err = d.ReactGlobalMessage(ctx, other.ID, group.ID, saved.ID, "👍", true); err != nil {
		t.Fatal(err)
	}
	if _, err = d.ReactGlobalMessage(ctx, other.ID, one.ID, saved.ID, "👍", false); err == nil {
		t.Fatal("cross-chat reaction allowed")
	}
	keys, err := d.DeletePersonalArtifact(ctx, sender.ID, a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := d.RetireArtifactBlobs(ctx, keys); err != nil || len(deleted) != 0 {
		t.Fatalf("attachment lost %v %v", deleted, err)
	}
	attachment := saved.Attachments[0].ID
	if _, err = d.GlobalAttachment(ctx, late.ID, group.ID, attachment); err == nil {
		t.Fatal("outsider saw file")
	}
	if _, err = d.AddGlobalMember(ctx, sender.ID, group.ID, late.ID, false); err == nil {
		t.Fatal("history widened without acknowledgement")
	}
	if _, err = d.AddGlobalMember(ctx, sender.ID, group.ID, late.ID, true); err != nil {
		t.Fatal(err)
	}
	page, err := d.GlobalMessages(ctx, late.ID, group.ID, 0, "EARLY")
	if err != nil || len(page.Messages) != 1 || len(page.Messages[0].Reactions) != 1 || page.Messages[0].Body != msg.Body {
		t.Fatalf("new member history %+v %v", page, err)
	}
	if file, err := d.GlobalAttachment(ctx, late.ID, group.ID, attachment); err != nil || file.BlobKey != a.BlobKey {
		t.Fatalf("new member file %+v %v", file, err)
	}
	p, err := d.SavePersonalAgent(ctx, sender.ID, "", PersonalAgentInput{Name: "Scout", Engine: "claude", Instructions: "private"})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := d.PublishAgent(ctx, sender.ID, p.ID, PublishAgentInput{Name: "Scout", Instructions: "public", Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.InviteGlobalAgent(ctx, other.ID, group.ID, pub.ID, 1); err == nil {
		t.Fatal("other user invited agent without owner")
	}
	invited, err := d.InviteGlobalAgent(ctx, sender.ID, group.ID, pub.ID, 1)
	if err != nil || len(invited.Agents) != 1 || invited.Agents[0].JoinSeq != 1 {
		t.Fatalf("join %+v %v", invited, err)
	}
	newer, err := d.SendGlobalMessage(ctx, late.ID, group.ID, GlobalMessageInput{ClientNonce: "b", Body: "now visible"})
	if err != nil {
		t.Fatal(err)
	}
	if view, err := d.GlobalAgentContext(ctx, sender.ID, group.ID, pub.ID); err != nil || len(view.Messages) != 1 || view.Messages[0].ID != newer.ID {
		t.Fatalf("context %+v %v", view, err)
	}
	if err = d.GlobalRead(ctx, other.ID, group.ID, newer.Seq); err != nil {
		t.Fatal(err)
	}
	if chats, err := d.GlobalChats(ctx, late.ID); err != nil || len(chats) != 1 || chats[0].LastPreview != "now visible" || chats[0].LastAt == nil {
		t.Fatalf("last preview %+v %v", chats, err)
	}
	if feed, err := d.Activity(ctx, late.ID, "all", "", 0); err != nil || len(feed.Items) != 1 || feed.Items[0].ActorID != sender.ID || feed.Items[0].Preview != msg.Body || feed.Items[0].Kind != "direct" || feed.Items[0].MessageID != saved.ID || feed.Items[0].Seq != saved.Seq || feed.Items[0].SpaceID != "global" || len(feed.UnreadMessages) != 0 {
		t.Fatalf("direct feed %+v %v", feed, err)
	}
	if err = d.LeaveGlobalChat(ctx, late.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.GlobalAttachment(ctx, late.ID, group.ID, attachment); err == nil {
		t.Fatal("departed member saw file")
	}
	if feed, err := d.Activity(ctx, late.ID, "all", "", 0); err != nil || len(feed.Items) != 0 {
		t.Fatalf("departed feed %+v %v", feed, err)
	}
	if err = d.Block(ctx, other.ID, sender.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.GlobalMessages(ctx, sender.ID, one.ID, 0, ""); err == nil {
		t.Fatal("blocked direct accessible")
	}
	if _, err = d.GlobalMessages(ctx, other.ID, group.ID, 0, ""); err == nil {
		t.Fatal("blocker still in shared group")
	}
	if _, err = d.GlobalMessages(ctx, third.ID, group.ID, 0, ""); err != nil {
		t.Fatalf("third person lost group: %v", err)
	}
	if err = d.RequestFriend(ctx, sender.ID, other.Username); err == nil {
		t.Fatal("request bypassed block")
	}
	if _, err = d.AddGlobalMember(ctx, sender.ID, group.ID, other.ID, true); err == nil {
		t.Fatal("added blocked user")
	}
}

func TestGlobalChatsNamedGrantIsolationInviterDepartureAndRejoin(t *testing.T) {
	t.Setenv("MISTY_SOCIAL", "1")
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "1")
	t.Setenv("MISTY_PERSONAL_AGENTS", "1")
	f := newArtifactsFixture(t, "global-boundaries")
	d, ctx := f.database, f.ctx
	owner, peer, third, late := f.owner, f.crew, f.rest, f.stranger
	for _, user := range []*User{peer, third, late} {
		if err := d.RequestFriend(ctx, owner.ID, user.Username); err != nil {
			t.Fatal(err)
		}
		if err := d.RespondFriend(ctx, user.ID, owner.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	group, err := d.CreateGlobalChat(ctx, owner.ID, GlobalChatInput{UserIDs: []string{peer.ID, third.ID}, ShareHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.SavePersonalArtifact(ctx, owner.ID, personalInput(newArtifactID(), 1, "independent-copy"))
	if err != nil {
		t.Fatal(err)
	}
	private, err := d.CreateLibraryGrant(ctx, owner.ID, a.ID, peer.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	send := func(nonce string) GlobalMessage {
		t.Helper()
		msg, err := d.SendGlobalMessage(ctx, owner.ID, group.ID, GlobalMessageInput{ClientNonce: nonce, Body: nonce + " /library/shared/" + private.ID + "/content", Attachments: []GlobalAttachmentInput{{ID: a.ID, Version: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.ReactGlobalMessage(ctx, peer.ID, group.ID, msg.ID, "👍", true); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	early := send("early")
	p, err := d.SavePersonalAgent(ctx, owner.ID, "", PersonalAgentInput{Name: "Scout", Engine: "claude", Instructions: "private"})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := d.PublishAgent(ctx, owner.ID, p.ID, PublishAgentInput{Name: "Scout", Instructions: "public", Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	invite := func(chat string) GlobalChat {
		t.Helper()
		c, err := d.InviteGlobalAgent(ctx, owner.ID, chat, pub.ID, 1)
		if err != nil || len(c.Agents) != 1 {
			t.Fatalf("agent invitation: %v", err)
		}
		return c
	}
	if c := invite(group.ID); c.Agents[0].JoinSeq != early.Seq {
		t.Fatal("join point")
	}
	after := send("after")
	if _, err = d.AddGlobalMember(ctx, owner.ID, group.ID, late.ID, true); err != nil {
		t.Fatal(err)
	}
	page, err := d.GlobalMessages(ctx, late.ID, group.ID, 0, "")
	if err != nil || len(page.Messages) != 2 || page.Messages[0].Body != early.Body || len(page.Messages[0].Attachments) != 1 || len(page.Messages[0].Reactions) != 1 {
		t.Fatalf("human history: %v", err)
	}
	if _, err = d.SharedLibraryContent(ctx, late.ID, private.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("group membership expanded a named grant: %v", err)
	}
	if _, err = d.SharedLibraryContent(ctx, peer.ID, private.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.RevokeLibraryGrant(ctx, owner.ID, private.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.GlobalAttachment(ctx, late.ID, group.ID, early.Attachments[0].ID); err != nil {
		t.Fatalf("revocation erased the independent copy: %v", err)
	}
	view, err := d.GlobalAgentContext(ctx, owner.ID, group.ID, pub.ID)
	if err != nil || len(view.Messages) != 1 || view.Messages[0].ID != after.ID || len(view.Messages[0].Attachments)+len(view.Messages[0].Reactions) != 0 {
		t.Fatalf("agent received extra context: %v", err)
	}
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "0")
	if _, err = d.GlobalAgentContext(ctx, owner.ID, group.ID, pub.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("disabled scope: %v", err)
	}
	t.Setenv("MISTY_AGENT_INSTALLATIONS", "1")
	if err = d.LeaveGlobalChat(ctx, owner.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.GlobalAgentContext(ctx, peer.ID, group.ID, pub.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("departed inviter still granted context: %v", err)
	}
	if _, err = d.GlobalMessages(ctx, owner.ID, group.ID, 0, "early"); err == nil {
		t.Fatal("departed inviter searched history")
	}
	if _, err = d.ReactGlobalMessage(ctx, owner.ID, group.ID, early.ID, "👍", true); err == nil {
		t.Fatal("departed inviter reacted")
	}
	if _, err = d.SendGlobalMessage(ctx, owner.ID, group.ID, GlobalMessageInput{ClientNonce: "late", Body: "late"}); err == nil {
		t.Fatal("departed inviter wrote")
	}
	if _, err = d.GlobalAttachment(ctx, owner.ID, group.ID, early.Attachments[0].ID); err == nil {
		t.Fatal("departed inviter downloaded group file")
	}
	if _, err = d.GlobalAttachment(ctx, peer.ID, group.ID, early.Attachments[0].ID); err != nil {
		t.Fatalf("remaining group lost its file: %v", err)
	}
	between, err := d.SendGlobalMessage(ctx, peer.ID, group.ID, GlobalMessageInput{Body: "between invitations", ClientNonce: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.AddGlobalMember(ctx, peer.ID, group.ID, owner.ID, true); err != nil {
		t.Fatal(err)
	}
	if c := invite(group.ID); c.Agents[0].JoinSeq != between.Seq {
		t.Fatal("stale join point")
	}
	if view, err = d.GlobalAgentContext(ctx, owner.ID, group.ID, pub.ID); err != nil || len(view.Messages) != 0 {
		t.Fatalf("reinvited agent inherited history: %v", err)
	}
	if _, err = d.SendGlobalMessage(ctx, late.ID, group.ID, GlobalMessageInput{Body: "member message", ClientNonce: "m"}); err != nil {
		t.Fatal(err)
	}
	one, err := d.CreateGlobalChat(ctx, owner.ID, GlobalChatInput{UserIDs: []string{late.ID}})
	if err != nil {
		t.Fatal(err)
	}
	invite(one.ID)
	if err = d.Block(ctx, late.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if view, err = d.GlobalAgentContext(ctx, owner.ID, group.ID, pub.ID); err != nil || len(view.Messages) != 0 {
		t.Fatalf("blocked user still in agent context: %v", err)
	}
	if page, err = d.GlobalMessages(ctx, third.ID, group.ID, 0, "member message"); err != nil || len(page.Messages) != 1 {
		t.Fatalf("remaining member lost history: %v", err)
	}
	if err = d.Unblock(ctx, late.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.GlobalAgentContext(ctx, owner.ID, one.ID, pub.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("unblocking resurrected direct agent grant: %v", err)
	}
}
