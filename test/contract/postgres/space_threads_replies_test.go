package db

import (
	"errors"
	"fmt"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f channelsFixture) say(t *testing.T, user *User, conversationID, text string) *SpaceMessage {
	t.Helper()
	message, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, user.ID, f.space.ID, conversationID, []MessageSpan{{Type: "text", Text: text}}, nil, nil, "")
	if err != nil {
		t.Fatalf("message %q error = %v", text, err)
	}
	return message
}

func (f channelsFixture) reply(t *testing.T, user *User, conversationID, rootID, text string) *SpaceMessage {
	t.Helper()
	message, _, err := f.database.CreateSpaceThreadReplyWithClientNonce(f.ctx, user.ID, f.space.ID, conversationID, []MessageSpan{{Type: "text", Text: text}}, nil, nil, rootID, "")
	if err != nil {
		t.Fatalf("reply %q error = %v", text, err)
	}
	return message
}

func messageTexts(items []SpaceMessage) []string {
	out := []string{}
	for _, item := range items {
		if len(item.Content) > 0 {
			out = append(out, item.Content[0].Text)
		}
	}
	return out
}

func TestThreadRepliesPageInOrderAndStayOutOfTheChannel(t *testing.T) {
	f := newChannelsFixture(t, "threads-pages")
	channel := f.channel(t, "design")
	root := f.say(t, f.owner, channel.ID, "root")
	f.say(t, f.crew, channel.ID, "beside")
	replies := []*SpaceMessage{}
	for index := 0; index < 5; index++ {
		replies = append(replies, f.reply(t, f.crew, channel.ID, root.ID, fmt.Sprintf("reply %d", index)))
	}
	if _, _, err := f.database.CreateSpaceThreadReplyWithClientNonce(f.ctx, f.crew.ID, f.space.ID, channel.ID, []MessageSpan{{Type: "text", Text: "nested"}}, nil, nil, replies[0].ID, ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a reply to a reply opened a thread: %v", err)
	}

	latest, hasOlder, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, root.ID, 0, 2)
	if err != nil || !hasOlder || !sameStrings(messageTexts(latest), []string{"reply 3", "reply 4"}) {
		t.Fatalf("latest page = %v, older=%v, %v", messageTexts(latest), hasOlder, err)
	}
	older, hasOlder, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, root.ID, latest[0].Seq, 10)
	if err != nil || hasOlder || !sameStrings(messageTexts(older), []string{"reply 0", "reply 1", "reply 2"}) {
		t.Fatalf("older page = %v, older=%v, %v", messageTexts(older), hasOlder, err)
	}
	after, err := f.database.SpaceThreadRepliesAfter(f.ctx, f.rest.ID, f.space.ID, root.ID, replies[2].Seq, 0)
	if err != nil || !sameStrings(messageTexts(after), []string{"reply 3", "reply 4"}) {
		t.Fatalf("replies after reply 2 = %v, %v", messageTexts(after), err)
	}
	if _, _, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, replies[1].ID, 0, 10); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a reply read as a thread root: %v", err)
	}
	if _, _, err := f.database.SpaceThreadReplies(f.ctx, f.stranger.ID, f.space.ID, root.ID, 0, 10); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the thread: %v", err)
	}
	if _, err := f.database.SpaceThreadRepliesAfter(f.ctx, f.stranger.ID, f.space.ID, root.ID, 0, 10); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger followed the thread: %v", err)
	}

	channelMessages, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID, 0, 0)
	if err != nil || !sameStrings(messageTexts(channelMessages), []string{"beside", "root"}) {
		t.Fatalf("channel = %v, %v", messageTexts(channelMessages), err)
	}
	if channelMessages[1].ReplyCount != 5 || channelMessages[1].LastReplyAt == nil || channelMessages[0].ReplyCount != 0 {
		t.Fatalf("thread summary = %d %v", channelMessages[1].ReplyCount, channelMessages[1].LastReplyAt)
	}
	page, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID, channelMessages[0].Seq, 0)
	if err != nil || !sameStrings(messageTexts(page), []string{"root"}) {
		t.Fatalf("channel before beside = %v, %v", messageTexts(page), err)
	}
	if _, err := f.database.SpaceConversationMessages(f.ctx, f.stranger.ID, f.space.ID, channel.ID, 0, 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the channel: %v", err)
	}
}

func TestThreadsListWhatEachPersonFollowsWithTheirUnreadCount(t *testing.T) {
	f := newChannelsFixture(t, "threads-follow")
	channel := f.channel(t, "launch")
	root := f.say(t, f.owner, channel.ID, "plan")
	quiet := f.say(t, f.owner, channel.ID, "nobody answers")
	f.reply(t, f.crew, channel.ID, root.ID, "first")
	last := f.reply(t, f.crew, channel.ID, root.ID, "second")

	ownerThreads, err := f.database.SpaceThreads(f.ctx, f.owner.ID, f.space.ID, 0)
	if err != nil || len(ownerThreads) != 1 || ownerThreads[0].Root.ID != root.ID || ownerThreads[0].ReplyCount != 2 || ownerThreads[0].UnreadCount != 2 {
		t.Fatalf("owner threads = %#v, %v", ownerThreads, err)
	}
	crewThreads, err := f.database.SpaceThreads(f.ctx, f.crew.ID, f.space.ID, 0)
	if err != nil || len(crewThreads) != 1 || crewThreads[0].UnreadCount != 0 {
		t.Fatalf("a replier's own replies count as unread: %#v, %v", crewThreads, err)
	}
	if restThreads, err := f.database.SpaceThreads(f.ctx, f.rest.ID, f.space.ID, 0); err != nil || len(restThreads) != 0 {
		t.Fatalf("someone who never joined follows %#v, %v", restThreads, err)
	}
	if _, err := f.database.SpaceThreads(f.ctx, f.stranger.ID, f.space.ID, 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger listed threads: %v", err)
	}

	if err := f.database.MarkSpaceThreadRead(f.ctx, f.owner.ID, f.space.ID, root.ID, -1); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("negative read mark: %v", err)
	}
	if err := f.database.MarkSpaceThreadRead(f.ctx, f.owner.ID, f.space.ID, root.ID, last.Seq+1000); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MarkSpaceThreadRead(f.ctx, f.owner.ID, f.space.ID, root.ID, root.Seq); err != nil {
		t.Fatalf("an older mark should be a no-op: %v", err)
	}
	ownerThreads, err = f.database.SpaceThreads(f.ctx, f.owner.ID, f.space.ID, 0)
	if err != nil || len(ownerThreads) != 1 || ownerThreads[0].UnreadCount != 0 {
		t.Fatalf("after reading, owner threads = %#v, %v", ownerThreads, err)
	}
	if err := f.database.MarkSpaceThreadRead(f.ctx, f.rest.ID, f.space.ID, quiet.ID, 0); err != nil {
		t.Fatal(err)
	}
	if restThreads, err := f.database.SpaceThreads(f.ctx, f.rest.ID, f.space.ID, 0); err != nil || len(restThreads) != 0 {
		t.Fatalf("a root with no replies listed as a thread: %#v, %v", restThreads, err)
	}
	if err := f.database.MarkSpaceThreadRead(f.ctx, f.stranger.ID, f.space.ID, root.ID, 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger marked a thread read: %v", err)
	}
}

func TestThreadsInAChannelSomeoneLostAccessToDisappearFromTheirList(t *testing.T) {
	f := newChannelsFixture(t, "threads-lost")
	channel := f.channel(t, "secrets")
	root := f.say(t, f.rest, channel.ID, "question")
	f.reply(t, f.crew, channel.ID, root.ID, "answer")
	if threads, err := f.database.SpaceThreads(f.ctx, f.rest.ID, f.space.ID, 0); err != nil || len(threads) != 1 {
		t.Fatalf("rest threads before = %#v, %v", threads, err)
	}
	if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, []SpaceConversationOverwrite{
		{RoleID: f.everyone(t).ID, Deny: []string{spaces.PermissionMessagesRead}},
	}); err != nil {
		t.Fatal(err)
	}
	if threads, err := f.database.SpaceThreads(f.ctx, f.rest.ID, f.space.ID, 0); err != nil || len(threads) != 0 {
		t.Fatalf("rest still sees a thread in a channel they can't read: %#v, %v", threads, err)
	}
	if _, _, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, root.ID, 0, 10); err == nil {
		t.Fatal("rest read replies in a channel they can't read")
	}
	if threads, err := f.database.SpaceThreads(f.ctx, f.owner.ID, f.space.ID, 0); err != nil || len(threads) != 0 {
		t.Fatalf("owner never followed: %#v, %v", threads, err)
	}
}

func TestDeletingAThreadRootTakesItsRepliesAlong(t *testing.T) {
	f := newChannelsFixture(t, "threads-delete")
	channel := f.channel(t, "cleanup")
	root := f.say(t, f.crew, channel.ID, "root")
	reply := f.reply(t, f.rest, channel.ID, root.ID, "reply")
	other := f.say(t, f.rest, channel.ID, "rest's own")
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.rest.ID, f.space.ID, channel.ID, root.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleted someone else's message: %v", err)
	}
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.stranger.ID, f.space.ID, channel.ID, other.ID); err == nil {
		t.Fatal("a stranger deleted a message")
	}
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.rest.ID, f.space.ID, channel.ID, other.ID); err != nil {
		t.Fatalf("deleting one's own message: %v", err)
	}
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.rest.ID, f.space.ID, channel.ID, other.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleting it twice: %v", err)
	}
	cursor := f.lastEventID(t, f.crew.ID)
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.owner.ID, f.space.ID, channel.ID, root.ID); err != nil {
		t.Fatalf("the owner deletes a member's message: %v", err)
	}
	if _, _, err := f.database.SpaceThreadReplies(f.ctx, f.crew.ID, f.space.ID, root.ID, 0, 10); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("the deleted thread still reads: %v", err)
	}
	left, err := f.database.SpaceConversationMessages(f.ctx, f.crew.ID, f.space.ID, channel.ID, 0, 0)
	if err != nil || len(left) != 0 {
		t.Fatalf("channel after deletes = %v, %v", messageTexts(left), err)
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.crew.ID, cursor, 1000)
	if err != nil {
		t.Fatal(err)
	}
	deleted := map[string]bool{}
	for _, event := range events {
		if event.EventType == "message.deleted" {
			deleted[event.EntityID] = true
		}
	}
	if !deleted[root.ID] || !deleted[reply.ID] {
		t.Fatalf("deletion events = %v, want the root and its reply", deleted)
	}
}
