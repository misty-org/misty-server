package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) threadReactions(t *testing.T, userID, threadID, key string) []AgentThreadReaction {
	t.Helper()
	entries, err := f.database.AgentThreadEntries(f.ctx, userID, f.space.ID, threadID, 0)
	if err != nil {
		t.Fatalf("AgentThreadEntries() error = %v", err)
	}
	for _, entry := range entries {
		if entry.Key == key {
			return entry.Reactions
		}
	}
	t.Fatalf("no entry %s in %#v", key, entries)
	return nil
}

func TestAnyMemberReactsToAnAgentThreadOnce(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-react")
	f.putThread(t, f.crew.ID, "thread-r", "Reactions", "working")
	if _, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "thread-r", []AgentThreadEntryInput{
		{Key: "reply-1", Kind: "reply", Body: "Done"}, {Key: "reply-2", Kind: "reply", Body: "Also done"},
	}); err != nil {
		t.Fatal(err)
	}
	react := func(userID, emoji string, on bool) {
		t.Helper()
		if err := f.database.SetAgentThreadReaction(f.ctx, userID, f.space.ID, "thread-r", "reply-1", emoji, on); err != nil {
			t.Fatalf("SetAgentThreadReaction(%s) error = %v", emoji, err)
		}
	}
	react(f.rest.ID, " 👍 ", true)
	react(f.rest.ID, "👍", true)
	react(f.owner.ID, "👍", true)
	react(f.owner.ID, "🎉", true)

	got := f.threadReactions(t, f.rest.ID, "thread-r", "reply-1")
	if len(got) != 2 || got[0].Emoji != "👍" || got[0].Count != 2 || !got[0].Mine || got[1].Emoji != "🎉" || got[1].Count != 1 || got[1].Mine {
		t.Fatalf("reactions seen by rest = %#v", got)
	}
	if other := f.threadReactions(t, f.rest.ID, "thread-r", "reply-2"); len(other) != 0 {
		t.Fatalf("reactions leaked onto another entry: %#v", other)
	}

	react(f.rest.ID, "👍", false)
	got = f.threadReactions(t, f.owner.ID, "thread-r", "reply-1")
	if len(got) != 2 || got[0].Count != 1 || !got[0].Mine {
		t.Fatalf("after taking one back = %#v", got)
	}

	if err := f.database.SetAgentThreadReaction(f.ctx, f.rest.ID, f.space.ID, "thread-r", "missing", "👍", true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("reacting to a missing entry = %v", err)
	}
	for _, emoji := range []string{"", "  ", strings.Repeat("a", 33)} {
		if err := f.database.SetAgentThreadReaction(f.ctx, f.rest.ID, f.space.ID, "thread-r", "reply-1", emoji, true); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("reaction %q = %v, want invalid", emoji, err)
		}
	}
}

func TestRemovedMembersLoseTheirAgentThreadReactions(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-react-leave")
	f.putThread(t, f.crew.ID, "thread-l", "Leaving", "working")
	if _, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "thread-l",
		[]AgentThreadEntryInput{{Key: "reply", Kind: "reply", Body: "Shipped"}}); err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{f.rest.ID, f.owner.ID} {
		if err := f.database.SetAgentThreadReaction(f.ctx, userID, f.space.ID, "thread-l", "reply", "🚀", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatalf("RemoveSpaceMember() error = %v", err)
	}
	got := f.threadReactions(t, f.owner.ID, "thread-l", "reply")
	if len(got) != 1 || got[0].Count != 1 || !got[0].Mine {
		t.Fatalf("reactions after the member left = %#v", got)
	}
	if err := f.database.SetAgentThreadReaction(f.ctx, f.rest.ID, f.space.ID, "thread-l", "reply", "🚀", true); err == nil {
		t.Fatal("a removed member still reacts")
	}
}
