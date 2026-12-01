package db

import (
	"errors"
	"fmt"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func pinnedIDs(t *testing.T, f channelsFixture, user *User, conversationID string) []string {
	t.Helper()
	pins, err := f.database.SpacePinnedMessages(f.ctx, user.ID, f.space.ID, conversationID)
	if err != nil {
		t.Fatalf("SpacePinnedMessages error = %v", err)
	}
	out := []string{}
	for _, pin := range pins {
		out = append(out, pin.ID)
	}
	return out
}

func TestPinningIsForThoseWhoManageMessages(t *testing.T) {
	f := newChannelsFixture(t, "pins-rights")
	channel := f.channel(t, "announcements")
	first := f.say(t, f.rest, channel.ID, "first")
	second := f.say(t, f.crew, channel.ID, "second")
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.rest.ID, f.space.ID, channel.ID, first.ID, true); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member pinned: %v", err)
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.stranger.ID, f.space.ID, channel.ID, first.ID, true); err == nil {
		t.Fatal("a stranger pinned")
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, channel.ID, "msg_missing", true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("pinning a missing message: %v", err)
	}
	other := f.channel(t, "elsewhere")
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, other.ID, first.ID, true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("pinning a message in another channel: %v", err)
	}
	f.grant(t, f.crew, "Moderators", spaces.PermissionMessagesManage)
	for _, message := range []*SpaceMessage{first, second, first} {
		if err := f.database.SetSpaceMessagePinned(f.ctx, f.crew.ID, f.space.ID, channel.ID, message.ID, true); err != nil {
			t.Fatalf("a moderator pinned: %v", err)
		}
	}
	if got := pinnedIDs(t, f, f.rest, channel.ID); len(got) != 2 || got[0] != second.ID || got[1] != first.ID {
		t.Fatalf("pins = %v, want newest first and no duplicates", got)
	}
	if got := pinnedIDs(t, f, f.rest, other.ID); len(got) != 0 {
		t.Fatalf("pins leaked into another channel: %v", got)
	}
	if _, err := f.database.SpacePinnedMessages(f.ctx, f.stranger.ID, f.space.ID, channel.ID); err == nil {
		t.Fatal("a stranger listed pins")
	}
	cursor := f.lastEventID(t, f.rest.ID)
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, channel.ID, second.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := pinnedIDs(t, f, f.rest, channel.ID); len(got) != 1 || got[0] != first.ID {
		t.Fatalf("pins after unpinning = %v", got)
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, cursor, 1000)
	if err != nil {
		t.Fatal(err)
	}
	unpinned := false
	for _, event := range events {
		unpinned = unpinned || event.EventType == "message.unpinned" && event.EntityID == second.ID
	}
	if !unpinned {
		t.Fatal("readers should hear about the unpin")
	}
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.rest.ID, f.space.ID, channel.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if got := pinnedIDs(t, f, f.rest, channel.ID); len(got) != 0 {
		t.Fatalf("a deleted message stayed pinned: %v", got)
	}
}

func TestAChannelHoldsAtMostFiftyPins(t *testing.T) {
	f := newChannelsFixture(t, "pins-limit")
	channel := f.channel(t, "busy")
	for index := 0; index < 50; index++ {
		message := f.say(t, f.owner, channel.ID, fmt.Sprintf("pin %d", index))
		if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, channel.ID, message.ID, true); err != nil {
			t.Fatalf("pin %d: %v", index, err)
		}
	}
	extra := f.say(t, f.owner, channel.ID, "one too many")
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, channel.ID, extra.ID, true); !errors.Is(err, ErrSpaceLimit) {
		t.Fatalf("the 51st pin: %v", err)
	}
	if got := pinnedIDs(t, f, f.crew, channel.ID); len(got) != 50 {
		t.Fatalf("pins = %d", len(got))
	}
}

func TestPinsInASharedSpaceGroupStillNeedAModerator(t *testing.T) {
	f := newChannelsFixture(t, "pins-group")
	group, err := f.database.CreateGroupDirectConversation(f.ctx, f.rest.ID, f.space.ID, []string{f.crew.ID, f.owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	message := f.say(t, f.crew, group.ID, "remember this")
	err = f.database.SetSpaceMessagePinned(f.ctx, f.rest.ID, f.space.ID, group.ID, message.ID, true)
	if !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a group in a shared Space still needs messages.manage to pin: %v", err)
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, group.ID, message.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := pinnedIDs(t, f, f.rest, group.ID); len(got) != 1 {
		t.Fatalf("group pins = %v", got)
	}
}
