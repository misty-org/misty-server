package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func talkEventThreadRoot(t *testing.T, f channelsFixture, user *User, after int64, eventType, entityID string) (string, bool) {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, user.ID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.EventType == eventType && event.EntityID == entityID {
			var payload struct {
				ThreadRootID string `json:"thread_root_id"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			return payload.ThreadRootID, true
		}
	}
	return "", false
}

func TestTalkThreadRepliesCarryTheirRootThroughEditsReactionsAndDeletes(t *testing.T) {
	f := newChannelsFixture(t, "talk-thread-reply")
	channel := f.channel(t, "general")
	root := f.say(t, f.owner, channel.ID, "root")
	reply := f.reply(t, f.crew, channel.ID, root.ID, "first")
	f.reply(t, f.rest, channel.ID, root.ID, "second")
	f.reply(t, f.owner, channel.ID, root.ID, "third")
	page, more, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, root.ID, 0, 0)
	if err != nil || more || !slices.Equal(messageTexts(page), []string{"first", "second", "third"}) {
		t.Fatalf("replies with no limit = %v, %v, %v", messageTexts(page), more, err)
	}

	cursor := f.lastEventID(t, f.rest.ID)
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, reply.ID, plainSpans("first, edited"), nil); err != nil {
		t.Fatal(err)
	}
	if rootID, ok := talkEventThreadRoot(t, f, f.rest, cursor, "message.updated", reply.ID); !ok || rootID != root.ID {
		t.Fatalf("the edit of a reply names root %q (found %v), want %s", rootID, ok, root.ID)
	}
	if _, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.crew.ID, f.space.ID, channel.ID, reply.ID, "🎉 🎉"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a reaction with a space in it: %v", err)
	}
	reacted, err := f.database.AddSpaceConversationMessageReaction(f.ctx, f.rest.ID, f.space.ID, channel.ID, reply.ID, " 🎉 ")
	if err != nil || reacted.ThreadRootID != root.ID || reacted.ReplyCount != 0 || len(reacted.Reactions) != 1 || reacted.Reactions[0].Emoji != "🎉" {
		t.Fatalf("reacting to a reply = %#v, %v", reacted, err)
	}

	cursor = f.lastEventID(t, f.rest.ID)
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, channel.ID, reply.ID); err != nil {
		t.Fatal(err)
	}
	if rootID, ok := talkEventThreadRoot(t, f, f.rest, cursor, "message.deleted", reply.ID); !ok || rootID != root.ID {
		t.Fatalf("the deletion of a reply names root %q (found %v), want %s", rootID, ok, root.ID)
	}
	left, _, err := f.database.SpaceThreadReplies(f.ctx, f.rest.ID, f.space.ID, root.ID, 0, 0)
	if err != nil || !slices.Equal(messageTexts(left), []string{"second", "third"}) {
		t.Fatalf("replies after deleting one = %v, %v", messageTexts(left), err)
	}
	channelMessages, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, channel.ID, 0, 50)
	if err != nil || len(channelMessages) != 1 || channelMessages[0].ID != root.ID || channelMessages[0].ReplyCount != 2 {
		t.Fatalf("the root after a reply went = %#v, %v", channelMessages, err)
	}
}

func TestTalkMembersWhoLostReadCannotDeleteOrPinInTheSpaceChat(t *testing.T) {
	f := newChannelsFixture(t, "talk-lost-read")
	message, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, plainSpans("mine"), nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	everyone := f.everyone(t)
	kept := slices.DeleteFunc(slices.Clone(everyone.Permissions), func(p string) bool { return p == spaces.PermissionMessagesRead })
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &kept}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.crew.ID, f.space.ID, message.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("deleting one's own message without read: %v", err)
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.crew.ID, f.space.ID, "", message.ID, true); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("pinning without read: %v", err)
	}
	if pinned, err := f.database.SpacePinnedMessages(f.ctx, f.owner.ID, f.space.ID, ""); err != nil || len(pinned) != 0 {
		t.Fatalf("pins after refused pin = %#v, %v", pinned, err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_messages WHERE id=$1`, message.ID); n != 1 {
		t.Fatalf("the message is gone after a refused delete (%d)", n)
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.owner.ID, f.space.ID, "", message.ID, true); err != nil {
		t.Fatalf("the owner pinning: %v", err)
	}
	if err := f.database.DeleteSpaceMessage(f.ctx, f.owner.ID, f.space.ID, message.ID); err != nil {
		t.Fatalf("the owner deleting: %v", err)
	}
}

func TestTalkAttachmentsGoOutOnceAndOnlyFromTheirUploader(t *testing.T) {
	f := newChannelsFixture(t, "talk-attachments")
	photo := createTestImage(t, f.database, f.crew.ID, f.space.ID, "photo.jpg", "d")
	send := func(user *User, ids ...string) error {
		_, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, user.ID, f.space.ID, plainSpans("look"), nil, ids, "", "")
		return err
	}
	if err := send(f.owner, photo.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sending someone else's upload: %v", err)
	}
	if err := send(f.crew, "space_attachment_missing"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sending an attachment that doesn't exist: %v", err)
	}
	if err := send(f.crew, photo.ID); err != nil {
		t.Fatal(err)
	}
	if err := send(f.crew, photo.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("sending the same upload twice: %v", err)
	}
	if n := count(t, f.database, `SELECT count(*) FROM space_messages WHERE space_id=$1`, f.space.ID); n != 1 {
		t.Fatalf("messages after refused sends = %d, want 1", n)
	}
}

func TestTalkPairConversationsMentionOnlyTheirTwoPeople(t *testing.T) {
	f := newChannelsFixture(t, "talk-pair-mentions")
	pair, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	mention := func(user *User) []MessageSpan {
		return []MessageSpan{{Type: "text", Text: "hey "}, {Type: "mention", UserID: user.ID, Label: user.Username}}
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.owner.ID, f.space.ID, pair.ID, mention(f.rest), nil, nil, ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("mentioning someone outside the pair: %v", err)
	}
	said, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.owner.ID, f.space.ID, pair.ID, mention(f.crew), nil, nil, "")
	if err != nil || said.Content[1].UserID != f.crew.ID {
		t.Fatalf("mentioning the other person = %#v, %v", said, err)
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.owner.ID, f.space.ID, pair.ID, said.ID, mention(f.rest), nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("editing in someone outside the pair: %v", err)
	}
	quiet := f.role(t, "Quiet")
	roleMention := []MessageSpan{{Type: "text", Text: "hey "}, {Type: "mention", RoleID: quiet.ID, Label: quiet.Name}}
	plain, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, pair.ID, plainSpans("hey"), nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.crew.ID, f.space.ID, pair.ID, plain.ID, roleMention, nil); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member editing in a role that can't be mentioned: %v", err)
	}
	if edited, err := f.database.UpdateSpaceConversationMessage(f.ctx, f.owner.ID, f.space.ID, pair.ID, said.ID, roleMention, nil); err != nil || edited.Content[1].RoleID != quiet.ID {
		t.Fatalf("the owner editing in the role = %#v, %v", edited, err)
	}
}

func TestTalkSearchReadsRoleMentionsAndIgnoresEmptyQueries(t *testing.T) {
	f := newChannelsFixture(t, "talk-search-roles")
	crew := f.role(t, "Crew")
	if _, _, err := f.database.CreateSpaceMessageWithReferencesAndClientNonce(f.ctx, f.owner.ID, f.space.ID, []MessageSpan{
		{Type: "text", Text: "zephyrine drill for "}, {Type: "mention", RoleID: crew.ID, Label: "@Crew"},
	}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	hits, err := f.database.SearchSpaces(f.ctx, f.rest.ID, "zephyrine", f.space.ID, true, true, 20)
	if err != nil || len(hits) != 1 || hits[0].Kind != "message" || hits[0].Text != "zephyrine drill for @Crew" {
		t.Fatalf("SearchSpaces = %#v, %v", hits, err)
	}
	if notes, err := f.database.SearchSpaceNotes(f.ctx, f.rest.ID, f.space.ID, " && ", 20); err != nil || len(notes) != 0 {
		t.Fatalf("SearchSpaceNotes(punctuation) = %#v, %v", notes, err)
	}
	if messages, err := f.database.SearchSpaceMessages(f.ctx, f.rest.ID, f.space.ID, "  ", 20); err != nil || len(messages) != 0 {
		t.Fatalf("SearchSpaceMessages(blank) = %#v, %v", messages, err)
	}
	if _, err := f.database.SearchSpaceMessages(f.ctx, f.stranger.ID, f.space.ID, "  ", 20); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger's blank search: %v", err)
	}
}
