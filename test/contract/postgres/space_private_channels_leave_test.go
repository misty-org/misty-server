package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f rolesFixture) rejoin(t *testing.T, member *User) {
	t.Helper()
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, f.space.ID, member.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, member.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestLeavingDropsSinglesAndLeavesTheOtherADirectChat(t *testing.T) {
	f := newAgentFixture(t, "private-leave")
	single := f.single(t, f.crew.ID)
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "before I go"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if count(t, f.database, `SELECT count(*) FROM space_conversations WHERE id=$1`, single.ID) != 0 {
		t.Fatal("the leaver's single channel is still there")
	}
	kept := listedChannel(t, f, f.rest.ID, direct.ID)
	if kept == nil || kept.LeftUserID == nil || *kept.LeftUserID != f.crew.ID || kept.LeftName == "" || kept.LeftAt == nil ||
		slices.Contains(kept.Permissions, "messages.write") || len(kept.Participants) != 1 {
		t.Fatalf("the other person's direct chat after the leave = %#v", kept)
	}
	if messages, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, direct.ID, 0, 50); err != nil || len(messages) != 1 {
		t.Fatalf("the history the other person keeps = %d messages, %v", len(messages), err)
	}
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.rest.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "hello?"}}, nil, nil, "", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("writing into a direct chat whose other side left: %v", err)
	}
	if _, err := f.database.SpaceConversationMessages(f.ctx, f.crew.ID, f.space.ID, direct.ID, 0, 50); err == nil {
		t.Fatal("the leaver still reads the direct chat")
	}
	updates := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.updated' AND entity_id=$1
		AND payload->>'viewer_user_id'=$2 AND payload->>'left_at' IS NOT NULL`, direct.ID, f.rest.ID)
	if updates != 1 {
		t.Fatalf("the other person heard of the leave %d times", updates)
	}

	f.rejoin(t, f.crew)
	fresh, created := f.direct(t, f.crew.ID, f.rest.ID)
	if !created || fresh.ID == direct.ID {
		t.Fatal("a direct chat after rejoining reopened the old history")
	}
	if listedChannel(t, f, f.crew.ID, direct.ID) != nil {
		t.Fatal("the leaver got the old direct chat back by rejoining")
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.rest.ID, f.space.ID, direct.ID); err != nil {
		t.Fatalf("the one who stayed deleting the left direct chat: %v", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if seen := listedChannel(t, f, f.crew.ID, fresh.ID); seen == nil || seen.LeftUserID == nil || *seen.LeftUserID != f.rest.ID {
		t.Fatalf("after a removal the other side sees %#v", seen)
	}
}

func TestASingleChannelBecomesMultiWithItsHistory(t *testing.T) {
	f := newAgentFixture(t, "private-multi")
	single := f.single(t, f.crew.ID)
	title := "Pricing audit"
	thread, err := f.database.CreateAgentThread(f.ctx, f.crew.ID, f.space.ID, single.ID, AgentThreadInput{Open: true, Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.rest.ID, f.space.ID, single.ID, nil); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone else sharing a single channel: %v", err)
	}
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, nil); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("sharing without managing channels: %v", err)
	}
	stewards := f.role(t, "Stewards", spaces.PermissionChannelsManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{stewards.ID}); err != nil {
		t.Fatal(err)
	}
	multi, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, nil)
	if err != nil || multi.Audience != "space" || !multi.VisibleToSpace || multi.CategoryID == nil {
		t.Fatalf("the shared channel = %#v, %v", multi, err)
	}
	if count(t, f.database, `SELECT count(*) FROM space_agents WHERE agent_id=$1 AND visibility='public'`, threadAgentID) != 1 {
		t.Fatal("a Multi channel's private agent stayed private")
	}
	threads, err := f.database.AgentThreads(f.ctx, f.rest.ID, f.space.ID, single.ID)
	if err != nil || len(threads) != 2 || !slices.ContainsFunc(threads, func(item AgentThread) bool { return item.ID == thread.ID }) {
		t.Fatalf("a member's view of the shared history = %#v, %v", threads, err)
	}
	if seen := listedChannel(t, f, f.owner.ID, single.ID); seen == nil || !sqlReads(t, f, single.ID, f.owner.ID) {
		t.Fatal("the Space doesn't see the shared channel")
	}
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sharing a Multi channel again: %v", err)
	}
}

func TestMultiChannelsRequireExplicitPromotionOfPrivateAgent(t *testing.T) {
	f := newAgentFixture(t, "private-multi-agent")
	stewards := f.role(t, "Stewards", spaces.PermissionChannelsManage)
	for _, member := range []*User{f.crew, f.rest} {
		if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, member.ID, []string{stewards.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.rest.ID, f.space.ID, "Scout", nil, nil, "agent", threadAgentID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a Multi channel for someone else's private agent: %v", err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.crew.ID, f.space.ID, "Scout", nil, nil, "agent", threadAgentID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("implicit widening: %v", err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.crew.ID, f.space.ID, "Scout", nil, nil, "agent", threadAgentID, ""); err != nil {
		t.Fatal(err)
	}
	if count(t, f.database, `SELECT count(*) FROM space_agents WHERE agent_id=$1 AND visibility='public'`, threadAgentID) != 1 {
		t.Fatal("the maker's agent behind a Multi channel stayed private")
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("making a Multi channel's agent private again: %v", err)
	}
}

func TestRolesNeverReachSingleOrDirectChannels(t *testing.T) {
	f := newAgentFixture(t, "private-roles")
	single := f.single(t, f.crew.ID)
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	everyone := f.everyone(t)
	none := []string{"messages.read", "messages.write"}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &none}); err != nil {
		t.Fatal(err)
	}
	if removed := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.removed' AND entity_id IN ($1,$2)`,
		single.ID, direct.ID); removed != 0 {
		t.Fatalf("a role change announced %d removals from private channels", removed)
	}
	if listedChannel(t, f, f.owner.ID, single.ID) != nil || listedChannel(t, f, f.owner.ID, direct.ID) != nil {
		t.Fatal("the Space's owner reaches a private channel through roles")
	}
	if listedChannel(t, f, f.crew.ID, single.ID) == nil || listedChannel(t, f, f.rest.ID, direct.ID) == nil {
		t.Fatal("a role change took a private channel from its members")
	}
}

func TestSharingASingleCarriesItsAccessInTheSameStep(t *testing.T) {
	f := newAgentFixture(t, "private-multi-access")
	stewards := f.role(t, "Stewards", spaces.PermissionChannelsManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{stewards.ID}); err != nil {
		t.Fatal(err)
	}
	single := f.single(t, f.crew.ID)
	everyone := f.everyone(t)
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, []SpaceConversationOverwrite{
		{UserID: f.rest.ID, Allow: []string{PermissionMessagesManage}},
	}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("granting what the maker doesn't hold: %v", err)
	}
	if _, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, []SpaceConversationOverwrite{
		{RoleID: "00000000-0000-0000-0000-000000000000", Deny: []string{PermissionMessagesRead}},
	}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an override for a role the Space doesn't have: %v", err)
	}
	if seen := listedChannel(t, f, f.crew.ID, single.ID); seen == nil || seen.Audience != "single" {
		t.Fatalf("a refused share still changed the channel: %#v", seen)
	}
	var mark int64
	if err := f.database.Conn.QueryRow(`SELECT COALESCE(max(id),0) FROM space_events`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	multi, err := f.database.MakeSpaceChannelMulti(f.ctx, f.crew.ID, f.space.ID, single.ID, []SpaceConversationOverwrite{
		{RoleID: everyone.ID, Deny: []string{PermissionMessagesRead}},
		{UserID: f.crew.ID, Allow: []string{PermissionMessagesRead}},
	})
	if err != nil || multi.Audience != "space" || len(multi.Overwrites) != 2 {
		t.Fatalf("sharing with its access = %#v, %v", multi, err)
	}
	if listedChannel(t, f, f.rest.ID, single.ID) != nil || sqlReads(t, f, single.ID, f.rest.ID) {
		t.Fatal("someone the access leaves out reads the shared channel")
	}
	if !sqlReads(t, f, single.ID, f.crew.ID) || !sqlReads(t, f, single.ID, f.owner.ID) {
		t.Fatal("the maker or the Space's owner lost the shared channel")
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, mark, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.EntityID == single.ID {
			t.Fatalf("someone the access leaves out heard of the share: %s %s", event.EventType, event.Payload)
		}
	}
}

func TestAnAgentStaysPublicWhileSomeoneElsesSingleUsesIt(t *testing.T) {
	f := newAgentFixture(t, "private-single-agent")
	stewards := f.role(t, "Stewards", spaces.PermissionChannelsManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{stewards.ID}); err != nil {
		t.Fatal(err)
	}
	f.single(t, f.crew.ID)
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatalf("the owner's own single channel holding their agent public: %v", err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	other := f.single(t, f.rest.ID)
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("making an agent private under someone else's single channel: %v", err)
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.rest.ID, f.space.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatalf("making the agent private once that channel is gone: %v", err)
	}
}
