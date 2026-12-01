package db

import (
	"slices"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func spaceTexts(t *testing.T, f rolesFixture, userID, spaceID string) []string {
	t.Helper()
	messages, err := f.database.SpaceMessages(f.ctx, userID, spaceID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, message := range messages {
		parts := []string{}
		for _, span := range message.Content {
			parts = append(parts, span.Text)
		}
		out = append(out, strings.Join(parts, ""))
	}
	return out
}

func directWith(t *testing.T, f rolesFixture, userID string, people int) *DirectConversation {
	t.Helper()
	directs, err := f.database.Directs(f.ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	for index := range directs {
		if len(directs[index].Members) == people {
			return &directs[index]
		}
	}
	t.Fatalf("no direct of %d people among %#v", people, directs)
	return nil
}

func TestSpaceDirectMessagesMoveIntoDirectsWithTheirHistory(t *testing.T) {
	f := newRolesFixture(t, "dm-migration")
	say := func(userID, conversationID, text string, attachmentIDs ...string) {
		t.Helper()
		if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, userID, f.space.ID, conversationID,
			[]MessageSpan{{Type: "text", Text: text}}, nil, attachmentIDs, ""); err != nil {
			t.Fatal(err)
		}
	}
	pair, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	group, err := f.database.CreateGroupDirectConversation(f.ctx, f.owner.ID, f.space.ID, []string{f.crew.ID, f.rest.ID})
	if err != nil {
		t.Fatal(err)
	}
	makeFriends(t, f.database, f.ctx, f.owner, f.crew)
	existing, err := f.database.OpenDirect(f.ctx, f.owner.ID, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	file := f.attachment(t, "notes.txt", "a", 9)
	say(f.owner.ID, pair.ID, "hello crew", file.Attachment.ID)
	say(f.crew.ID, pair.ID, "hi owner")
	say(f.rest.ID, group.ID, "hello all")
	say(f.owner.ID, "", "in the open channel")

	if err := f.database.MigrateSpaceDirectMessages(f.ctx); err != nil {
		t.Fatalf("MigrateSpaceDirectMessages() error = %v", err)
	}
	conversations, err := f.database.SpaceConversations(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, conversation := range conversations {
		if conversation.Kind == "dm" {
			t.Fatalf("a DM stayed in the Space: %#v", conversation)
		}
	}
	if got := spaceTexts(t, f, f.owner.ID, f.space.ID); !slices.Equal(got, []string{"in the open channel"}) {
		t.Fatalf("the Space's own messages = %v, want only the open channel's", got)
	}
	moved := directWith(t, f, f.crew.ID, 2)
	if moved.ID != existing.ID {
		t.Fatalf("the pair's DM went to %s, want the direct they already had (%s)", moved.ID, existing.ID)
	}
	pairTexts := spaceTexts(t, f, f.crew.ID, existing.ID)
	if len(pairTexts) != 2 || !slices.Contains(pairTexts, "hi owner") {
		t.Fatalf("the pair's history = %v", pairTexts)
	}
	note := "hello crew\n📎 notes.txt (kept in " + f.space.Name + ")"
	if !slices.Contains(pairTexts, note) {
		t.Fatalf("the pair's history = %q, want the attachment named and left in the Space", pairTexts)
	}
	groupDirect := directWith(t, f, f.rest.ID, 3)
	if got := spaceTexts(t, f, f.rest.ID, groupDirect.ID); !slices.Equal(got, []string{"hello all"}) {
		t.Fatalf("the group's history = %v", got)
	}
	if err := f.database.MigrateSpaceDirectMessages(f.ctx); err != nil {
		t.Fatalf("a second migration error = %v", err)
	}
	directs, err := f.database.Directs(f.ctx, f.owner.ID)
	if err != nil || len(directs) != 2 {
		t.Fatalf("after a second run Directs() = %#v, %v, want the same two", directs, err)
	}
}

func TestSpaceDirectMessagesWithOnePersonLeftAreDropped(t *testing.T) {
	f := newRolesFixture(t, "dm-migration-alone")
	pair, err := f.database.DirectMemberConversation(f.ctx, f.owner.ID, f.space.ID, f.rest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.rest.ID, f.space.ID, pair.ID,
		[]MessageSpan{{Type: "text", Text: "bye"}}, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE users SET lifecycle_state='deleted' WHERE id=$1`, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MigrateSpaceDirectMessages(f.ctx); err != nil {
		t.Fatal(err)
	}
	if directs, err := f.database.Directs(f.ctx, f.owner.ID); err != nil || len(directs) != 0 {
		t.Fatalf("Directs() = %#v, %v, want none for a DM with one person left", directs, err)
	}
	if left := count(t, f.database, `SELECT count(*) FROM space_messages WHERE sender_user_id=$1`, f.rest.ID); left != 0 {
		t.Fatalf("%d messages of the dropped DM remain", left)
	}
}
