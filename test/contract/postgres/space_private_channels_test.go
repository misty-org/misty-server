package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func listedChannel(t *testing.T, f rolesFixture, userID, conversationID string) *SpaceConversation {
	t.Helper()
	items, err := f.database.SpaceConversations(f.ctx, userID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for index := range items {
		if items[index].ID == conversationID {
			return &items[index]
		}
	}
	return nil
}

func sqlReads(t *testing.T, f rolesFixture, conversationID, userID string) bool {
	t.Helper()
	return count(t, f.database, `SELECT count(*) FROM space_conversations WHERE id=$1 AND misty_can_read_space_conversation($1,$2)`,
		conversationID, userID) == 1
}

func (f rolesFixture) withoutEveryone(t *testing.T, permission string) {
	t.Helper()
	everyone := f.everyone(t)
	kept := slices.DeleteFunc(slices.Clone(everyone.Permissions), func(p string) bool { return p == permission })
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &kept}); err != nil {
		t.Fatal(err)
	}
}

func (f rolesFixture) direct(t *testing.T, userID, peerID string) (*SpaceConversation, bool) {
	t.Helper()
	channel, created, err := f.database.CreateSpaceChannel(f.ctx, userID, f.space.ID, NewSpaceChannel{Audience: "direct", PeerUserID: peerID})
	if err != nil || channel.Audience != "direct" || channel.Kind != "text" {
		t.Fatalf("CreateSpaceChannel(direct) = %#v, %v", channel, err)
	}
	return channel, created
}

func TestEveryoneStartsDirectChats(t *testing.T) {
	f := newRolesFixture(t, "private-defaults")
	everyone := f.everyone(t)
	if !slices.Contains(everyone.Permissions, spaces.PermissionDirectStart) {
		t.Fatalf("everyone = %v, want direct chats", everyone.Permissions)
	}
}

func TestDirectChatsAreTheTwoAlone(t *testing.T) {
	f := newRolesFixture(t, "private-direct")
	direct, created := f.direct(t, f.crew.ID, f.rest.ID)
	if !created || len(direct.Participants) != 2 || slices.Contains(direct.Permissions, PermissionChannelsManage) ||
		!slices.Contains(direct.Permissions, "messages.write") || direct.CategoryID == nil {
		t.Fatalf("the new direct chat = %#v", direct)
	}
	again, created := f.direct(t, f.rest.ID, f.crew.ID)
	if created || again.ID != direct.ID {
		t.Fatalf("opening it from the other side = %s (created %v), want %s", again.ID, created, direct.ID)
	}
	if listedChannel(t, f, f.owner.ID, direct.ID) != nil || sqlReads(t, f, direct.ID, f.owner.ID) || !sqlReads(t, f, direct.ID, f.rest.ID) {
		t.Fatal("the Space's owner reads a direct chat they're not in, or its member doesn't")
	}
	if _, err := f.database.SpaceConversationMessages(f.ctx, f.owner.ID, f.space.ID, direct.ID, 0, 50); err == nil {
		t.Fatal("the Space's owner read the direct chat's messages")
	}
	for _, peer := range []string{f.crew.ID, "", "user-not-here"} {
		if _, _, err := f.database.CreateSpaceChannel(f.ctx, f.crew.ID, f.space.ID, NewSpaceChannel{Audience: "direct", PeerUserID: peer}); err == nil {
			t.Fatalf("a direct chat with %q was made", peer)
		}
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.crew.ID, f.space.ID, direct.ID, "Ours"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("renaming a direct chat: %v", err)
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.crew.ID, f.space.ID, direct.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("deleting a direct chat both are still in: %v", err)
	}
	if err := f.database.HideSpaceConversation(f.ctx, f.rest.ID, f.space.ID, direct.ID); err != nil {
		t.Fatal(err)
	}
	if listedChannel(t, f, f.rest.ID, direct.ID) != nil || listedChannel(t, f, f.crew.ID, direct.ID) == nil {
		t.Fatal("hiding a direct chat hid it for the wrong person")
	}
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "hello"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if listedChannel(t, f, f.rest.ID, direct.ID) == nil {
		t.Fatal("a new message didn't bring the hidden direct chat back")
	}
	f.withoutEveryone(t, spaces.PermissionDirectStart)
	if _, _, err := f.database.CreateSpaceChannel(f.ctx, f.owner.ID, f.space.ID, NewSpaceChannel{Audience: "direct", PeerUserID: f.rest.ID}); err != nil {
		t.Fatalf("the owner holds every permission: %v", err)
	}
	if _, _, err := f.database.CreateSpaceChannel(f.ctx, f.rest.ID, f.space.ID, NewSpaceChannel{Audience: "direct", PeerUserID: f.owner.ID}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a direct chat without the permission: %v", err)
	}
}

func TestBlockingMakesADirectChatReadOnly(t *testing.T) {
	f := newRolesFixture(t, "private-block")
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	before, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "before the block"}}, nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.Block(f.ctx, f.rest.ID, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	for _, sender := range []*User{f.crew, f.rest} {
		if err := f.database.SetSpaceMessagePinned(f.ctx, sender.ID, f.space.ID, direct.ID, before.ID, true); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("%s pinned in a blocked direct chat: %v", sender.Email, err)
		}
		if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, sender.ID, f.space.ID, direct.ID,
			[]MessageSpan{{Type: "text", Text: "hi"}}, nil, nil, "", ""); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("%s wrote into a blocked direct chat: %v", sender.Email, err)
		}
		seen := listedChannel(t, f, sender.ID, direct.ID)
		if seen == nil || slices.Contains(seen.Permissions, "messages.write") || !slices.Contains(seen.Permissions, "messages.read") {
			t.Fatalf("%s sees the blocked direct chat as %#v", sender.Email, seen)
		}
		if grant, err := f.database.CallGrant(f.ctx, sender.ID, "space:"+f.space.ID+":voice:"+direct.ID); err != nil || grant.Join {
			t.Fatalf("a call in a blocked direct chat = %#v, %v", grant, err)
		}
	}
	for _, opener := range []*User{f.crew, f.rest} {
		other := f.rest
		if opener == f.rest {
			other = f.crew
		}
		if _, _, err := f.database.CreateSpaceChannel(f.ctx, opener.ID, f.space.ID, NewSpaceChannel{Audience: "direct", PeerUserID: other.ID}); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("opening a direct chat across a block: %v", err)
		}
	}
	if err := f.database.Unblock(f.ctx, f.rest.ID, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "again"}}, nil, nil, "", ""); err != nil {
		t.Fatalf("writing after the unblock: %v", err)
	}
	if grant, err := f.database.CallGrant(f.ctx, f.crew.ID, "space:"+f.space.ID+":voice:"+direct.ID); err != nil || !grant.Join {
		t.Fatalf("a call in a direct chat = %#v, %v", grant, err)
	}
}
