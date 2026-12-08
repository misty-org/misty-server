package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func TestChannelManagersRenameAndRestrictButCannotGrantWhatTheyLack(t *testing.T) {
	f := newChannelsFixture(t, "channel-access")
	channel := f.channel(t, "ops")
	f.grant(t, f.crew, "Stewards", spaces.PermissionChannelsManage)
	renamed, err := f.database.UpdateSpaceConversation(f.ctx, f.crew.ID, f.space.ID, channel.ID, "  operations ")
	if err != nil || renamed.Title != "operations" || renamed.CreatedByUserID != f.owner.ID {
		t.Fatalf("a channel manager renaming = %#v, %v", renamed, err)
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.crew.ID, f.space.ID, channel.ID, "  "); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a blank title: %v", err)
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.crew.ID, f.space.ID, "space_conversation_missing", "x"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("renaming a missing channel: %v", err)
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.stranger.ID, f.space.ID, channel.ID, "x"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger renamed: %v", err)
	}

	everyone := f.everyone(t)
	grantManage := []SpaceConversationOverwrite{{RoleID: everyone.ID, Allow: []string{spaces.PermissionMessagesManage}}}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.crew.ID, f.space.ID, channel.ID, grantManage); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager handed out messages.manage they don't hold: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.crew.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: "00000000-0000-0000-0000-000000000000", Deny: []string{spaces.PermissionMessagesWrite}},
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an overwrite for a role outside the Space: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.rest.ID, f.space.ID, channel.ID, nil); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member changed overwrites: %v", err)
	}
	readOnly, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.crew.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesWrite}},
	})
	if err != nil || len(readOnly.Overwrites) != 1 {
		t.Fatalf("a manager making the channel read-only = %#v, %v", readOnly, err)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.rest.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "hi"}}, nil, nil, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("posting into a read-only channel: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, grantManage); err != nil {
		t.Fatalf("the owner may grant anything: %v", err)
	}
	cleared, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, nil)
	if err != nil || len(cleared.Overwrites) != 0 {
		t.Fatalf("clearing overwrites = %#v, %v", cleared, err)
	}

	hidden, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesRead}},
	})
	if err != nil || len(hidden.Overwrites) != 1 {
		t.Fatalf("hiding the channel = %#v, %v", hidden, err)
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.crew.ID, f.space.ID, channel.ID, "peek"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a manager who can't read it renamed a hidden channel: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.crew.ID, f.space.ID, channel.ID, nil); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a manager who can't read it reopened a hidden channel: %v", err)
	}
}

func TestNoteAccessFollowsItsVisibility(t *testing.T) {
	f := newChannelsFixture(t, "item-access")
	audience := SpaceResourceAudience{Kind: SpaceAudienceSpace}
	shared, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Shared", audience, "", "public")
	if err != nil {
		t.Fatal(err)
	}
	private, err := f.database.CreateSpaceNoteWithVisibility(f.ctx, f.crew.ID, f.space.ID, "Mine", audience, "", "private")
	if err != nil {
		t.Fatal(err)
	}
	access, _, err := f.database.SpaceItemAccess(f.ctx, SpaceItemNote, f.crew.ID, f.space.ID, private.ID)
	if err != nil || !access.CanView || !access.CanEdit || !access.CanDelete {
		t.Fatalf("the creator's own private note = %#v, %v", access, err)
	}
	if _, _, err := f.database.SpaceItemAccess(f.ctx, SpaceItemNote, f.rest.ID, f.space.ID, private.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member reached a private note: %v", err)
	}
	access, _, err = f.database.SpaceItemAccess(f.ctx, SpaceItemNote, f.rest.ID, f.space.ID, shared.ID)
	if err != nil || !access.CanView {
		t.Fatalf("a member's view of a shared note = %#v, %v", access, err)
	}
	if _, _, err := f.database.SpaceItemAccess(f.ctx, SpaceItemNote, f.stranger.ID, f.space.ID, shared.ID); err == nil {
		t.Fatal("a stranger reached a shared note")
	}
	if _, _, err := f.database.SpaceItemAccess(f.ctx, "spreadsheet", f.crew.ID, f.space.ID, shared.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("an unknown kind: %v", err)
	}
	elsewhere := createTestSpace(t, f.database, f.ctx, f.crew.ID, "Elsewhere")
	if _, _, err := f.database.SpaceItemAccess(f.ctx, SpaceItemNote, f.crew.ID, elsewhere.ID, shared.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a note read through another Space: %v", err)
	}
	if _, err := f.database.SpaceItemLimitsForItem(f.ctx, "spreadsheet", shared.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("limits for an unknown kind: %v", err)
	}
	if limits, err := f.database.SpaceItemLimitsForItem(f.ctx, SpaceItemNote, "note_missing"); err != nil || limits.HistoryDays != nil {
		t.Fatalf("limits for a missing note = %#v, %v", limits, err)
	}
	if _, err := f.database.SpaceItemLimitsForItem(f.ctx, SpaceItemNote, shared.ID); err != nil {
		t.Fatalf("limits for a note = %v", err)
	}
}

func TestMemberOverwritesLetOnePersonInOrKeepThemOut(t *testing.T) {
	f := newChannelsFixture(t, "member-overwrites")
	channel := f.channel(t, "backroom")
	everyone := f.everyone(t)
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{UserID: f.stranger.ID, Allow: []string{spaces.PermissionMessagesRead}},
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an overwrite for someone outside the Space: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, UserID: f.crew.ID, Allow: []string{spaces.PermissionMessagesRead}},
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an overwrite naming a role and a member at once: %v", err)
	}
	set, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesRead}},
		{UserID: f.crew.ID, Allow: []string{spaces.PermissionMessagesRead}, Deny: []string{spaces.PermissionMessagesReact}},
	})
	if err != nil || len(set.Overwrites) != 2 || set.Overwrites[0].RoleID != everyone.ID || set.Overwrites[1].UserID != f.crew.ID ||
		set.Overwrites[1].RoleID != "" {
		t.Fatalf("setting a role's and a member's overwrites = %#v, %v", set, err)
	}
	message, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "in"}}, nil, nil, "")
	if err != nil {
		t.Fatalf("the member let in by name couldn't post: %v", err)
	}
	if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.crew.ID, f.space.ID, channel.ID, message.ID, "👍"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member denied reactions by name reacted: %v", err)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.rest.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "out"}}, nil, nil, ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member reached a channel opened to one person: %v", err)
	}
	crewRole := f.role(t, "Insiders")
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{crewRole.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, Deny: []string{spaces.PermissionMessagesRead}},
		{RoleID: crewRole.ID, Allow: []string{spaces.PermissionMessagesRead}},
		{UserID: f.rest.ID, Deny: []string{spaces.PermissionMessagesRead}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpacePinnedMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a member kept out by name read through a role's allow: %v", err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{UserID: f.crew.ID, Deny: []string{spaces.PermissionMessagesWrite}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	conversations, err := f.database.SpaceConversations(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range conversations {
		if conversation.ID == channel.ID && len(conversation.Overwrites) != 0 {
			t.Fatalf("a member's overwrites outlived their leaving: %#v", conversation.Overwrites)
		}
	}
}
