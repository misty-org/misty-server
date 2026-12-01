package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f channelsFixture) eventsFor(t *testing.T, user *User, entityID string) []string {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, user.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, event := range events {
		if event.EntityID == entityID {
			out = append(out, event.EventType)
		}
	}
	return out
}

func hasConversation(t *testing.T, f channelsFixture, user *User, conversationID string) bool {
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

func usedBytes(t *testing.T, f channelsFixture) int64 {
	t.Helper()
	usage, err := f.database.SpaceStorageUsage(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	return usage.SpaceUsedBytes
}

func TestDeletingAChannelTakesItsMessagesAndFilesForEveryone(t *testing.T) {
	f := newChannelsFixture(t, "channel-delete")
	channel := f.channel(t, "Launch")
	file := createTestImage(t, f.database, f.crew.ID, f.space.ID, "plan.jpg", "c")
	message, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "see the plan"}}, nil, []string{file.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	f.say(t, f.rest, channel.ID, "looks good")
	before := usedBytes(t, f)

	for _, user := range []*User{f.rest, f.crew} {
		if err := f.database.DeleteOrClearSpaceConversation(f.ctx, user.ID, f.space.ID, channel.ID); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("a member without channel rights deleted it: %v", err)
		}
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.stranger.ID, f.space.ID, channel.ID); err == nil {
		t.Fatal("a stranger deleted the channel")
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.owner.ID, f.space.ID, channel.ID); err != nil {
		t.Fatal(err)
	}
	if hasConversation(t, f, f.rest, channel.ID) {
		t.Fatal("the deleted channel is still listed")
	}
	if _, err := f.database.SpaceConversationMessages(f.ctx, f.owner.ID, f.space.ID, channel.ID, 0, 50); err == nil {
		t.Fatal("the deleted channel's messages still read")
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.crew.ID, f.space.ID, file.ID); err == nil {
		t.Fatal("the deleted channel's file still downloads")
	}
	if after := usedBytes(t, f); after >= before {
		t.Fatalf("storage used = %d, want less than %d once the file went", after, before)
	}
	if events := f.eventsFor(t, f.crew, message.ID); len(events) != 0 {
		t.Fatalf("the deleted message's events remain: %v", events)
	}
	for _, user := range []*User{f.crew, f.rest} {
		if events := f.eventsFor(t, user, channel.ID); !contains(events, "conversation.deleted") {
			t.Fatalf("%s was not told the channel went: %v", user.Email, events)
		}
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.owner.ID, f.space.ID, channel.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("deleting it twice = %v, want it treated as a channel nobody may touch", err)
	}
}

func TestAPrivateChannelsDeletionIsToldOnlyToItsReaders(t *testing.T) {
	f := newChannelsFixture(t, "channel-delete-private")
	channel := f.privateChannel(t)
	f.say(t, f.crew, channel.ID, "crew only")
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.owner.ID, f.space.ID, channel.ID); err != nil {
		t.Fatal(err)
	}
	if events := f.eventsFor(t, f.crew, channel.ID); !contains(events, "conversation.deleted") {
		t.Fatalf("a reader was not told: %v", events)
	}
	if events := f.eventsFor(t, f.rest, channel.ID); contains(events, "conversation.deleted") {
		t.Fatalf("a member who could not read the channel was told it went: %v", events)
	}
}

func TestChannelManagersDeleteChannelsButNeverDirectConversations(t *testing.T) {
	f := newChannelsFixture(t, "channel-delete-direct")
	f.grant(t, f.crew, "Builders", spaces.PermissionChannelsManage)
	channel := f.channel(t, "Builds")
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.crew.ID, f.space.ID, channel.ID); err != nil {
		t.Fatalf("a channel manager deleted a channel: %v", err)
	}
	direct, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.rest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.owner.ID, f.space.ID, direct.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("the owner deleted a direct conversation: %v", err)
	}
}

func TestUnsentFilesAreDiscardedOnlyByTheirUploaderOrWhenStale(t *testing.T) {
	f := newChannelsFixture(t, "unsent-files")
	draft := createTestImage(t, f.database, f.crew.ID, f.space.ID, "draft.jpg", "d")
	stale := createTestImage(t, f.database, f.rest.ID, f.space.ID, "stale.jpg", "e")
	sent := createTestImage(t, f.database, f.rest.ID, f.space.ID, "sent.jpg", "f")
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.rest.ID, f.space.ID, f.channel(t, "Files").ID, nil, nil, []string{sent.ID}, ""); err != nil {
		t.Fatal(err)
	}
	before := usedBytes(t, f)

	if err := f.database.DiscardUnsentAttachment(f.ctx, f.rest.ID, f.space.ID, draft.UploadID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.crew.ID, f.space.ID, draft.ID); err != nil {
		t.Fatalf("someone else's discard removed the draft: %v", err)
	}
	if err := f.database.DiscardUnsentAttachment(f.ctx, f.crew.ID, f.space.ID, draft.UploadID); err != nil {
		t.Fatal(err)
	}
	if usedBytes(t, f) >= before {
		t.Fatal("discarding the draft gave no room back")
	}
	if discarded, err := f.database.DiscardStaleUnsentAttachments(f.ctx, time.Hour, 10); err != nil || discarded != 0 {
		t.Fatalf("fresh unsent files swept = %d, %v", discarded, err)
	}
	discarded, err := f.database.DiscardStaleUnsentAttachments(f.ctx, -time.Minute, 0)
	if err != nil || discarded != 1 {
		t.Fatalf("stale unsent files swept = %d, %v, want only the one never sent", discarded, err)
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.rest.ID, f.space.ID, stale.ID); err == nil {
		t.Fatal("the stale unsent file still downloads")
	}
	if _, err := f.database.MessageAttachmentDownload(f.ctx, f.crew.ID, f.space.ID, sent.ID); err != nil {
		t.Fatalf("a sent file was swept: %v", err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
