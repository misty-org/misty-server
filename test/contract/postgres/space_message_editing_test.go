package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func plainSpans(value string) []MessageSpan {
	return []MessageSpan{{Type: "text", Text: value}}
}

func TestOnlyTheAuthorEditsAChannelMessage(t *testing.T) {
	f := newChannelsFixture(t, "message-edit")
	channel := f.channel(t, "Edits")
	message := f.say(t, f.crew, channel.ID, "frist")

	edited, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, message.ID, plainSpans("first"), nil)
	if err != nil || edited.EditedAt == nil || edited.Content[0].Text != "first" {
		t.Fatalf("the author's edit = %#v, %v", edited, err)
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.owner.ID, f.space.ID, channel.ID, message.ID, plainSpans("owner's words"), nil); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("the owner rewrote someone's message: %v", err)
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.stranger.ID, f.space.ID, channel.ID, message.ID, plainSpans("hi"), nil); err == nil {
		t.Fatal("a stranger edited the message")
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, message.ID, nil, nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an empty edit was accepted: %v", err)
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, "msg_missing", plainSpans("ghost"), nil); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("editing a missing message: %v", err)
	}
	mention := []MessageSpan{{Type: "text", Text: "ping "}, {Type: "mention", UserID: f.stranger.ID, Label: "stranger"}}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, message.ID, mention, nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an edit mentioned someone outside the channel: %v", err)
	}
	messages, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID, 0, 50)
	if err != nil || len(messages) != 1 || messages[0].Content[0].Text != "first" {
		t.Fatalf("what others read = %#v, %v", messages, err)
	}
	if events := f.eventsFor(t, f.rest, message.ID); !contains(events, "message.updated") {
		t.Fatalf("members were not told of the edit: %v", events)
	}
}

func TestReactionsCountOncePerPersonAndEmoji(t *testing.T) {
	f := newChannelsFixture(t, "message-react")
	channel := f.channel(t, "Reactions")
	message := f.say(t, f.crew, channel.ID, "ship it")

	for range 2 {
		if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.rest.ID, f.space.ID, channel.ID, message.ID, " 👍 "); err != nil {
			t.Fatal(err)
		}
	}
	reacted, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.owner.ID, f.space.ID, channel.ID, message.ID, "👍")
	if err != nil || len(reacted.Reactions) != 1 || reacted.Reactions[0].Count != 2 || !reacted.Reactions[0].ReactedByMe {
		t.Fatalf("reactions = %#v, %v", reacted, err)
	}
	for _, emoji := range []string{"", "two words", "🎉🎉🎉🎉🎉🎉🎉🎉🎉"} {
		if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.rest.ID, f.space.ID, channel.ID, message.ID, emoji); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("reaction %q accepted: %v", emoji, err)
		}
	}
	if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.stranger.ID, f.space.ID, channel.ID, message.ID, "👀"); err == nil {
		t.Fatal("a stranger reacted")
	}
	if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.rest.ID, f.space.ID, channel.ID, "msg_missing", "👀"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("reacting to a missing message: %v", err)
	}
	removed, err := f.database.RemoveSpaceConversationMessageReaction(f.ctx, f.rest.ID, f.space.ID, channel.ID, message.ID, "👍")
	if err != nil || len(removed.Reactions) != 1 || removed.Reactions[0].Count != 1 || removed.Reactions[0].ReactedByMe {
		t.Fatalf("after taking one back = %#v, %v", removed, err)
	}
	events := f.eventsFor(t, f.crew, message.ID)
	if !contains(events, "message.reaction_added") || !contains(events, "message.reaction_removed") {
		t.Fatalf("reaction events = %v", events)
	}
}

func TestSpaceChatMessagesAreDeletedByTheirAuthorOrAModerator(t *testing.T) {
	f := newChannelsFixture(t, "space-chat-delete")
	say := func(user *User, words string) *SpaceMessage {
		message, _, err := f.database.TestingCreateSpaceMessage(f.ctx, user.ID, f.space.ID, plainSpans(words), nil)
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	mine, theirs, moderated := say(f.crew, "mine"), say(f.rest, "theirs"), say(f.rest, "rude")

	if err := f.database.DeleteSpaceMessage(f.ctx, f.crew.ID, f.space.ID, theirs.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleted someone else's message: %v", err)
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.stranger.ID, f.space.ID, theirs.ID); err == nil {
		t.Fatal("a stranger deleted a message")
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.crew.ID, f.space.ID, mine.ID); err != nil {
		t.Fatalf("the author deleted their message: %v", err)
	}
	f.grant(t, f.crew, "Mods", spaces.PermissionMessagesRead, spaces.PermissionMessagesWrite, spaces.PermissionMessagesManage)
	if err := f.database.DeleteSpaceMessage(f.ctx, f.crew.ID, f.space.ID, moderated.ID); err != nil {
		t.Fatalf("a moderator deleted a message: %v", err)
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.crew.ID, f.space.ID, moderated.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleting it twice = %v, want not found", err)
	}
	messages, err := f.database.SpaceMessages(f.ctx, f.rest.ID, f.space.ID, 0, 50)
	if err != nil || !sameStrings(messageTexts(messages), []string{"theirs"}) {
		t.Fatalf("space chat = %v, %v", messageTexts(messages), err)
	}
	if events := f.eventsFor(t, f.rest, mine.ID); !sameStrings(events, []string{"message.deleted"}) {
		t.Fatalf("events for the deleted message = %v, want only its deletion", events)
	}
}

func TestSpaceChatPagesBackwardAndResendsAreKeptOnce(t *testing.T) {
	f := newChannelsFixture(t, "space-chat-pages")
	first, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, plainSpans("one"), nil, nil, "", "nonce-1")
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, plainSpans("one"), nil, nil, "", "nonce-1")
	if err != nil || again.ID != first.ID {
		t.Fatalf("a resend made %#v, %v, want the first message back", again, err)
	}
	for _, words := range []string{"two", "three", "four"} {
		if _, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.rest.ID, f.space.ID, plainSpans(words), nil); err != nil {
			t.Fatal(err)
		}
	}
	newest, err := f.database.SpaceMessages(f.ctx, f.owner.ID, f.space.ID, 0, 2)
	if err != nil || !sameStrings(messageTexts(newest), []string{"four", "three"}) {
		t.Fatalf("newest page = %v, %v", messageTexts(newest), err)
	}
	older, err := f.database.SpaceMessages(f.ctx, f.owner.ID, f.space.ID, newest[1].Seq, 2)
	if err != nil || !sameStrings(messageTexts(older), []string{"two", "one"}) {
		t.Fatalf("older page = %v, %v", messageTexts(older), err)
	}
	if _, err := f.database.SpaceMessages(f.ctx, f.stranger.ID, f.space.ID, 0, 50); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the space chat: %v", err)
	}
	if err := f.database.MarkSpaceRead(f.ctx, f.owner.ID, f.space.ID, 1<<40); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MarkSpaceRead(f.ctx, f.stranger.ID, f.space.ID, 1); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger marked the space read: %v", err)
	}
}
