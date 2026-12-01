package db

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f channelsFixture) talkJoin(t *testing.T, username string) *User {
	t.Helper()
	user, err := f.database.CreateUserWithUsername(username, username+"@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, f.space.ID, user.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, user.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	return user
}

func (f channelsFixture) talkConversationCount(t *testing.T, kind string) int64 {
	t.Helper()
	return count(t, f.database, `SELECT count(*) FROM space_conversations WHERE space_id=$1 AND kind=$2`, f.space.ID, kind)
}

func TestTalkMemberConversationsRefuseSelfOutsidersAndStrangers(t *testing.T) {
	f := newChannelsFixture(t, "talk-member-dm")
	if _, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, " "+f.owner.ID+" "); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a conversation with oneself: %v", err)
	}
	if _, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.stranger.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a conversation with someone outside the Space: %v", err)
	}
	if _, err := f.database.DirectMemberConversation(f.ctx, f.stranger.ID, f.space.ID, f.owner.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger opening a conversation in the Space: %v", err)
	}
	if n := f.talkConversationCount(t, "dm"); n != 0 {
		t.Fatalf("refused conversations left %d behind", n)
	}
	first, err := f.database.DirectMemberConversation(f.ctx, f.crew.ID, f.space.ID, f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
	if err != nil || again.ID != first.ID || again.VisibleToSpace || personParticipants(again) != 2 {
		t.Fatalf("opening the pair again = %#v, %v; want the same private pair", again, err)
	}
	if listsConversation(t, f, f.rest, first.ID) {
		t.Fatal("a third member sees the pair's conversation")
	}
}

func TestTalkChannelsTakeOnlySpaceMembersAsParticipants(t *testing.T) {
	f := newChannelsFixture(t, "talk-participants")
	refs := []SpaceActorRef{{Kind: "person", UserID: f.crew.ID}, {Kind: "person", UserID: f.stranger.ID}}
	if _, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "Planning", refs); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a channel naming someone outside the Space: %v", err)
	}
	if n := f.talkConversationCount(t, "standard"); n != 0 {
		t.Fatalf("the refused channel was kept (%d)", n)
	}
	channel, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "Planning", []SpaceActorRef{
		{Kind: "person", UserID: f.crew.ID}, {Kind: "person", UserID: " " + f.crew.ID}, {Kind: "agent", UserID: f.stranger.ID},
	})
	if err != nil || personParticipants(channel) != 3 {
		t.Fatalf("a channel with members = %#v, %v; want every member of the Space", channel, err)
	}
}

func TestTalkChannelManagersCannotCreateChannelsGrantingWhatTheyLack(t *testing.T) {
	f := newChannelsFixture(t, "talk-create-grants")
	f.grant(t, f.crew, "Stewards", spaces.PermissionChannelsManage)
	everyone := f.everyone(t)
	grant := []SpaceConversationOverwrite{{RoleID: everyone.ID, Allow: []string{spaces.PermissionMessagesManage}}}
	if _, err := f.database.CreateSpaceConversationWithOverwrites(f.ctx, f.crew.ID, f.space.ID, "Moderated", nil, grant); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager creating a channel that hands out messages.manage: %v", err)
	}
	for name, bad := range map[string][]SpaceConversationOverwrite{
		"not a channel permission": {{RoleID: everyone.ID, Allow: []string{spaces.PermissionSpaceDelete}}},
		"the same role twice":      {{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesWrite}}, {RoleID: everyone.ID}},
		"allowed and denied":       {{RoleID: everyone.ID, Allow: []string{spaces.PermissionMessagesWrite}, Deny: []string{spaces.PermissionMessagesWrite}}},
	} {
		if _, err := f.database.CreateSpaceConversationWithOverwrites(f.ctx, f.owner.ID, f.space.ID, "Bad", nil, bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("creating with %s: %v", name, err)
		}
	}
	if n := f.talkConversationCount(t, "standard"); n != 0 {
		t.Fatalf("refused channels were kept (%d)", n)
	}
	quiet, err := f.database.CreateSpaceConversationWithOverwrites(f.ctx, f.crew.ID, f.space.ID, "Announcements", nil,
		[]SpaceConversationOverwrite{{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesWrite}}})
	if err != nil || len(quiet.Overwrites) != 1 || quiet.Overwrites[0].RoleID != everyone.ID {
		t.Fatalf("a manager creating a read-only channel = %#v, %v", quiet, err)
	}
	for name, bad := range map[string][]SpaceConversationOverwrite{
		"not a channel permission": {{RoleID: everyone.ID, Deny: []string{spaces.PermissionRolesManage}}},
		"a blank role":             {{RoleID: " ", Deny: []string{spaces.PermissionMessagesWrite}}},
	} {
		if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, quiet.ID, bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("setting %s: %v", name, err)
		}
	}
	kept, err := f.database.SpaceConversations(f.ctx, f.owner.ID, f.space.ID)
	if err != nil || len(kept) != 1 || kept[0].ID != quiet.ID {
		t.Fatalf("channels after refused changes = %#v, %v", kept, err)
	}
}

func TestTalkHiddenChannelCannotBeMovedByAManagerWhoCannotRead(t *testing.T) {
	f := newChannelsFixture(t, "talk-place-hidden")
	f.grant(t, f.crew, "Stewards", spaces.PermissionChannelsManage)
	open := f.channel(t, "general")
	hidden, err := f.database.CreateSpaceConversationWithOverwrites(f.ctx, f.owner.ID, f.space.ID, "Board room", nil,
		[]SpaceConversationOverwrite{{RoleID: f.everyone(t).ID, Deny: []string{spaces.PermissionMessagesRead}}})
	if err != nil {
		t.Fatal(err)
	}
	category, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, "Leads")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.crew.ID, f.space.ID, hidden.ID, category.ID, ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a manager who can't read it moved a hidden channel: %v", err)
	}
	if got := channelOrder(t, f, category.ID); len(got) != 0 {
		t.Fatalf("the category holds %v after a refused move", got)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.crew.ID, f.space.ID, open.ID, category.ID, ""); err != nil {
		t.Fatalf("a manager moving a channel they read: %v", err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, hidden.ID, category.ID, open.ID); err != nil {
		t.Fatalf("the owner moving the hidden channel: %v", err)
	}
	if got := channelOrder(t, f, category.ID); !sameStrings(got, []string{"general", "Board room"}) {
		t.Fatalf("category order = %v", got)
	}
}

func TestTalkGroupTitlesAreCutToEightyCharacters(t *testing.T) {
	f := newChannelsFixture(t, "talk-long-title")
	long := []*User{}
	for _, letter := range []string{"a", "b", "c"} {
		long = append(long, f.talkJoin(t, strings.Repeat(letter, 29)+"x"))
	}
	group, err := f.database.CreateGroupDirectConversation(f.ctx, long[0].ID, f.space.ID, []string{long[1].ID, long[2].ID})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(group.Title) != 80 || !strings.HasSuffix(group.Title, "…") || !strings.HasPrefix(group.Title, long[0].Username+", ") {
		t.Fatalf("long group title = %q", group.Title)
	}
	first, second := long[0], long[1]
	if second.ID < first.ID {
		first, second = second, first
	}
	pair, err := f.database.DirectMemberConversation(f.ctx, long[0].ID, f.space.ID, long[1].ID)
	if err != nil || pair.Title != first.Username+" & "+second.Username {
		t.Fatalf("pair title = %q, %v", pair.Title, err)
	}
}
