package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f channelsFixture) member(t *testing.T, name string) *User {
	t.Helper()
	user, err := f.database.CreateUser(name+"@example.com", "password123")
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

func listsConversation(t *testing.T, f channelsFixture, user *User, conversationID string) bool {
	t.Helper()
	conversations, err := f.database.SpaceConversations(f.ctx, user.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range conversations {
		if conversation.ID == conversationID {
			return true
		}
	}
	return false
}

func personParticipants(conversation *SpaceConversation) int {
	count := 0
	for _, participant := range conversation.Participants {
		if participant.Kind != "agent" {
			count++
		}
	}
	return count
}

func TestGroupDirectMessagesNeedThreeMembersOfTheSpace(t *testing.T) {
	f := newChannelsFixture(t, "group-dm-create")
	for name, others := range map[string][]string{
		"alone":      {},
		"one other":  {f.crew.ID},
		"duplicates": {f.crew.ID, f.crew.ID, " " + f.crew.ID + " ", f.owner.ID},
		"a stranger": {f.crew.ID, f.stranger.ID},
		"blank ids":  {"", " ", f.crew.ID},
		"too many ids": func() []string {
			ids := []string{}
			for index := 0; index < 10; index++ {
				ids = append(ids, fmt.Sprintf("user-%d", index))
			}
			return ids
		}(),
	} {
		if _, err := f.database.CreateGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, others); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := f.database.CreateGroupDirectConversation(f.ctx, f.stranger.ID, f.space.ID, []string{f.crew.ID, f.rest.ID}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger started a group in the Space: %v", err)
	}
	outsider := f.member(t, "group-dm-create-outsider")
	group, err := f.database.CreateGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, []string{f.crew.ID, f.rest.ID})
	if err != nil {
		t.Fatal(err)
	}
	if group.Kind != "dm" || group.VisibleToSpace || personParticipants(group) != 3 {
		t.Fatalf("group = %#v", group)
	}
	for _, name := range []string{f.owner.Username, f.crew.Username, f.rest.Username} {
		if !strings.Contains(group.Title, name) {
			t.Fatalf("title %q leaves out %s", group.Title, name)
		}
	}
	if !listsConversation(t, f, f.rest, group.ID) || listsConversation(t, f, outsider, group.ID) {
		t.Fatal("the group should list for its people and nobody else in the Space")
	}
	f.say(t, f.rest, group.ID, "hello group")
	if _, err := f.database.SpaceConversationMessages(f.ctx, outsider.ID, f.space.ID, group.ID, 0, 0); err == nil {
		t.Fatal("someone outside the group read it")
	}
	if _, err := f.database.UpdateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, group.ID, "Renamed"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a group DM renamed like a channel: %v", err)
	}
}

func TestGroupDirectMessagesGrowShrinkAndCap(t *testing.T) {
	f := newChannelsFixture(t, "group-dm-members")
	joiner := f.member(t, "group-dm-members-joiner")
	group, err := f.database.CreateGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, []string{f.crew.ID, f.rest.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, joiner.ID, f.space.ID, group.ID, []string{joiner.ID}); err == nil {
		t.Fatal("someone outside the group added themselves")
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.crew.ID, f.space.ID, group.ID, []string{f.rest.ID, ""}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("adding only people already there: %v", err)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.crew.ID, f.space.ID, group.ID, []string{f.stranger.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("adding someone outside the Space: %v", err)
	}
	grown, err := f.database.AddGroupDirectMembers(f.ctx, f.crew.ID, f.space.ID, group.ID, []string{joiner.ID, f.rest.ID})
	if err != nil || personParticipants(grown) != 4 {
		t.Fatalf("AddGroupDirectMembers = %#v, %v", grown, err)
	}
	if !listsConversation(t, f, joiner, group.ID) {
		t.Fatal("the new member doesn't see the group")
	}
	many := []string{}
	for index := 0; index < 7; index++ {
		many = append(many, f.member(t, fmt.Sprintf("group-dm-members-extra%d", index)).ID)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.owner.ID, f.space.ID, group.ID, many); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("growing past ten people: %v", err)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.owner.ID, f.space.ID, group.ID, many[:6]); err != nil {
		t.Fatalf("growing to ten people: %v", err)
	}

	givePersonalAgent(t, f.rolesFixture, f.rest.ID, "scout", "Scout")
	givePersonalAgent(t, f.rolesFixture, f.crew.ID, "helper", "Helper")
	if err := f.database.AddConversationAgent(f.ctx, f.crew.ID, f.space.ID, group.ID, "scout", "Scout"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("bringing in someone else's agent: %v", err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.rest.ID, f.space.ID, group.ID, "", "Scout"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an agent with no id: %v", err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.rest.ID, f.space.ID, group.ID, "scout", "Scout"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.rest.ID, f.space.ID, group.ID, "scout", "Scout two"); err != nil {
		t.Fatalf("adding the same agent again should rename it: %v", err)
	}
	if err := f.database.RemoveConversationAgent(f.ctx, f.crew.ID, f.space.ID, group.ID, "scout"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone removed another person's agent: %v", err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.crew.ID, f.space.ID, group.ID, "helper", "Helper"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.RemoveConversationAgent(f.ctx, f.crew.ID, f.space.ID, group.ID, "helper"); err != nil {
		t.Fatal(err)
	}

	cursor := f.lastEventID(t, f.rest.ID)
	if err := f.database.LeaveGroupDirectConversation(f.ctx, f.rest.ID, f.space.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if listsConversation(t, f, f.rest, group.ID) {
		t.Fatal("the group still lists for someone who left")
	}
	if err := f.database.RemoveConversationAgent(f.ctx, f.owner.ID, f.space.ID, group.ID, "scout"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("the leaver's agent stayed behind: %v", err)
	}
	if err := f.database.LeaveGroupDirectConversation(f.ctx, f.rest.ID, f.space.ID, group.ID); err == nil {
		t.Fatal("leaving twice")
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, cursor, 1000)
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	for _, event := range events {
		removed = removed || event.EventType == "conversation.removed" && event.EntityID == group.ID
	}
	if !removed {
		t.Fatal("the leaver should be told the group is gone for them")
	}
}

func TestAgentsJoinOnlyDirectConversations(t *testing.T) {
	f := newChannelsFixture(t, "group-dm-agents")
	channel := f.channel(t, "general")
	givePersonalAgent(t, f.rolesFixture, f.owner.ID, "scout", "Scout")
	if err := f.database.AddConversationAgent(f.ctx, f.owner.ID, f.space.ID, channel.ID, "scout", "Scout"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an agent joined a channel: %v", err)
	}
	pair, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.owner.ID, f.space.ID, pair.ID, "scout", "Scout"); err != nil {
		t.Fatalf("an agent joining a one-to-one: %v", err)
	}
	if _, err := f.database.AddGroupDirectMembers(f.ctx, f.owner.ID, f.space.ID, pair.ID, []string{f.rest.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a one-to-one grew into a group: %v", err)
	}
	if err := f.database.LeaveGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, pair.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("leaving a one-to-one: %v", err)
	}
	if err := f.database.AddConversationAgent(f.ctx, f.rest.ID, f.space.ID, pair.ID, "scout", "Scout"); err == nil {
		t.Fatal("someone outside the pair added an agent to it")
	}
}
