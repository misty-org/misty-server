package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

const threadAgentID = "agent-crew-scout"

func newAgentThreadFixture(t *testing.T, prefix string) rolesFixture {
	t.Helper()
	f := newRolesFixture(t, prefix)
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.crew.ID, f.space.ID, threadAgentID, "Scout"); err != nil {
		t.Fatalf("defining the crew's agent: %v", err)
	}
	return f
}

func (f rolesFixture) putThread(t *testing.T, userID, threadID, title, state string) *AgentThread {
	t.Helper()
	thread, err := f.database.PutAgentThread(f.ctx, AgentThreadInput{UserID: userID, SpaceID: f.space.ID, ThreadID: threadID,
		AgentID: threadAgentID, Title: title, State: state})
	if err != nil {
		t.Fatalf("PutAgentThread(%s) error = %v", threadID, err)
	}
	return thread
}

func (f rolesFixture) threadEvents(t *testing.T, userID string, after int64) []SpaceEvent {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, userID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []SpaceEvent{}
	for _, event := range events {
		if strings.HasPrefix(event.EventType, "agent_thread.") {
			out = append(out, event)
		}
	}
	return out
}

func TestAgentThreadIsWrittenOnlyByItsPerson(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-owner")
	cursor := f.lastEventID(t, f.rest.ID)
	thread := f.putThread(t, f.crew.ID, "thread-1", "  Pricing audit  ", "working")
	if thread.OwnerUserID != f.crew.ID || thread.OwnerName != f.crew.Username || thread.Title != "Pricing audit" ||
		thread.State != "working" || thread.Entries != 0 || thread.AgentID != threadAgentID {
		t.Fatalf("thread = %#v", thread)
	}
	if events := f.threadEvents(t, f.rest.ID, cursor); len(events) != 1 || events[0].EventType != "agent_thread.updated" {
		t.Fatalf("members saw %#v, want one agent_thread.updated", events)
	}

	_, err := f.database.PutAgentThread(f.ctx, AgentThreadInput{UserID: f.rest.ID, SpaceID: f.space.ID, ThreadID: "thread-1",
		AgentID: threadAgentID, Title: "Hijacked", State: "resting"})
	if !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("another member retitled the thread: %v", err)
	}
	if _, err := f.database.PutAgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "thread-1",
		[]AgentThreadEntryInput{{Key: "a", Kind: "ask", Body: "me too"}}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("another member wrote into the thread: %v", err)
	}

	cursor = f.lastEventID(t, f.rest.ID)
	same := f.putThread(t, f.crew.ID, "thread-1", "Pricing audit", "working")
	if !same.UpdatedAt.Equal(thread.UpdatedAt) {
		t.Fatal("an unchanged put moved the thread")
	}
	if events := f.threadEvents(t, f.rest.ID, cursor); len(events) != 0 {
		t.Fatalf("an unchanged put announced %#v", events)
	}
	if moved := f.putThread(t, f.crew.ID, "thread-1", "Pricing audit", "needs-you"); moved.State != "needs-you" {
		t.Fatalf("state change = %#v", moved)
	}
}

func TestAgentThreadEntriesReadInOrderAndRewriteOnlyWhatChanged(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-entries")
	f.putThread(t, f.crew.ID, "thread-2", "Launch notes", "working")
	put := func(entries ...AgentThreadEntryInput) *AgentThread {
		t.Helper()
		thread, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "thread-2", entries)
		if err != nil {
			t.Fatalf("PutAgentThreadEntries() error = %v", err)
		}
		return thread
	}
	thread := put(AgentThreadEntryInput{Key: "ask-1", Kind: "ask", Body: "Draft the launch notes"},
		AgentThreadEntryInput{Key: "step-1", Kind: "step", Body: "Read CHANGELOG.md"},
		AgentThreadEntryInput{Key: "reply-1", Kind: "reply", Body: "Here is a draft"})
	if thread.Entries != 3 {
		t.Fatalf("entries = %d, want 3", thread.Entries)
	}
	entries, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "thread-2", 0)
	if err != nil || len(entries) != 3 {
		t.Fatalf("a member reading the thread = %#v, %v", entries, err)
	}
	if entries[0].Key != "ask-1" || entries[1].Key != "step-1" || entries[2].Key != "reply-1" ||
		entries[0].Seq >= entries[1].Seq || entries[1].Seq >= entries[2].Seq {
		t.Fatalf("entries out of order: %#v", entries)
	}

	cursor := f.lastEventID(t, f.rest.ID)
	put(AgentThreadEntryInput{Key: "ask-1", Kind: "ask", Body: "Draft the launch notes"})
	if events := f.threadEvents(t, f.rest.ID, cursor); len(events) != 0 {
		t.Fatalf("an unchanged entry announced %#v", events)
	}
	last := entries[2].Seq
	put(AgentThreadEntryInput{Key: "step-1", Kind: "step", Body: "Read CHANGELOG.md and NEWS.md"})
	later, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "thread-2", last)
	if err != nil || len(later) != 1 || later[0].Key != "step-1" || later[0].Body != "Read CHANGELOG.md and NEWS.md" {
		t.Fatalf("entries after %d = %#v, %v, want only the rewritten step", last, later, err)
	}
	events := f.threadEvents(t, f.rest.ID, cursor)
	if len(events) != 1 || events[0].EventType != "agent_thread.entries" || !strings.Contains(string(events[0].Payload), "step-1") ||
		strings.Contains(string(events[0].Payload), "ask-1") {
		t.Fatalf("entry events = %#v", events)
	}
}

func TestAgentThreadInputLimits(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-limits")
	f.putThread(t, f.crew.ID, "thread-3", "Limits", "resting")
	bad := []AgentThreadInput{
		{ThreadID: "has space", AgentID: threadAgentID, State: "working"},
		{ThreadID: strings.Repeat("x", 129), AgentID: threadAgentID, State: "working"},
		{ThreadID: "ok", AgentID: threadAgentID, State: "sleeping"},
		{ThreadID: "ok", AgentID: "", State: "working"},
		{ThreadID: "ok", AgentID: threadAgentID, State: "working", Title: strings.Repeat("t", 201)},
	}
	for _, in := range bad {
		in.UserID, in.SpaceID = f.crew.ID, f.space.ID
		if _, err := f.database.PutAgentThread(f.ctx, in); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("PutAgentThread(%+v) = %v, want invalid", in, err)
		}
	}
	tooMany := make([]AgentThreadEntryInput, 201)
	for i := range tooMany {
		tooMany[i] = AgentThreadEntryInput{Key: "k", Kind: "step", Body: "b"}
	}
	for _, entries := range [][]AgentThreadEntryInput{
		nil, tooMany,
		{{Key: "", Kind: "step", Body: "b"}},
		{{Key: "line\nbreak", Kind: "step", Body: "b"}},
		{{Key: "k", Kind: "thought", Body: "b"}},
		{{Key: "k", Kind: "step", Body: "   "}},
		{{Key: "k", Kind: "output", Body: strings.Repeat("é", 20001)}},
	} {
		if _, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "thread-3", entries); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("PutAgentThreadEntries(%d entries) = %v, want invalid", len(entries), err)
		}
	}
	if _, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "thread-missing",
		[]AgentThreadEntryInput{{Key: "k", Kind: "step", Body: "b"}}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("writing into a missing thread = %v", err)
	}
}

func TestAgentThreadsStayInsideSharedSpacesAndVisibleAgents(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-scope")
	f.putThread(t, f.crew.ID, "thread-4", "Shared", "working")
	stranger, err := f.database.CreateUser("thread-scope-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AgentThreads(f.ctx, stranger.ID, f.space.ID, ""); err == nil {
		t.Fatal("a stranger listed the Space's agent threads")
	}
	if _, err := f.database.AgentThreadEntries(f.ctx, stranger.ID, f.space.ID, "thread-4", 0); err == nil {
		t.Fatal("a stranger read an agent thread")
	}
	personal := personalSpace(t, f.database, f.ctx, f.crew.ID)
	if _, err := f.database.AgentThreads(f.ctx, f.crew.ID, personal.ID, ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("Personal has shared agent threads: %v", err)
	}

	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatalf("making the agent private: %v", err)
	}
	if threads, err := f.database.AgentThreads(f.ctx, f.rest.ID, f.space.ID, ""); err != nil || len(threads) != 0 {
		t.Fatalf("threads of a private agent listed to another member: %#v, %v", threads, err)
	}
	if _, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "thread-4", 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member read a private agent's thread: %v", err)
	}
	if err := f.database.SetAgentThreadReaction(f.ctx, f.rest.ID, f.space.ID, "thread-4", "k", "👍", true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member reacted in a private agent's thread: %v", err)
	}
	if _, err := f.database.PutAgentThread(f.ctx, AgentThreadInput{UserID: f.rest.ID, SpaceID: f.space.ID, ThreadID: "thread-5",
		AgentID: threadAgentID, State: "working"}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("another member started a thread with a private agent: %v", err)
	}
	if threads, err := f.database.AgentThreads(f.ctx, f.crew.ID, f.space.ID, threadAgentID); err != nil || len(threads) != 1 {
		t.Fatalf("the agent's own person lost its threads: %#v, %v", threads, err)
	}
}

func TestAgentThreadsListNewestFirstPerAgent(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-list")
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.rest.ID, f.space.ID, "agent-rest-writer", "Writer"); err != nil {
		t.Fatal(err)
	}
	f.putThread(t, f.crew.ID, "older", "Older", "resting")
	f.putThread(t, f.crew.ID, "newer", "Newer", "working")
	if _, err := f.database.PutAgentThread(f.ctx, AgentThreadInput{UserID: f.rest.ID, SpaceID: f.space.ID, ThreadID: "writer-1",
		AgentID: "agent-rest-writer", Title: "Copy", State: "working"}); err != nil {
		t.Fatal(err)
	}
	f.putThread(t, f.crew.ID, "older", "Older, revisited", "working")
	all, err := f.database.AgentThreads(f.ctx, f.owner.ID, f.space.ID, "")
	if err != nil || len(all) != 3 || all[0].ID != "older" {
		t.Fatalf("all threads = %#v, %v, want the revisited one first", all, err)
	}
	scout, err := f.database.AgentThreads(f.ctx, f.owner.ID, f.space.ID, threadAgentID)
	if err != nil || len(scout) != 2 || scout[0].ID != "older" || scout[1].ID != "newer" {
		t.Fatalf("Scout's threads = %#v, %v", scout, err)
	}
}

func TestAgentThreadDeletionBelongsToItsPersonAndModerators(t *testing.T) {
	f := newAgentThreadFixture(t, "thread-delete")
	f.putThread(t, f.crew.ID, "keep", "Keep", "working")
	f.putThread(t, f.crew.ID, "drop", "Drop", "working")
	if err := f.database.DeleteAgentThread(f.ctx, f.rest.ID, f.space.ID, "keep"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleted someone else's thread: %v", err)
	}
	if err := f.database.DeleteAgentThread(f.ctx, f.owner.ID, f.space.ID, "keep"); err != nil {
		t.Fatalf("the Space's owner deleting a thread: %v", err)
	}
	moderator := f.role(t, "Moderators", spaces.PermissionMessagesManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{moderator.ID}); err != nil {
		t.Fatal(err)
	}
	cursor := f.lastEventID(t, f.crew.ID)
	if err := f.database.DeleteAgentThread(f.ctx, f.rest.ID, f.space.ID, "drop"); err != nil {
		t.Fatalf("a moderator deleting a thread: %v", err)
	}
	if events := f.threadEvents(t, f.crew.ID, cursor); len(events) != 1 || events[0].EventType != "agent_thread.removed" {
		t.Fatalf("removal events = %#v", events)
	}
	if err := f.database.DeleteAgentThread(f.ctx, f.crew.ID, f.space.ID, "drop"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleting a deleted thread = %v", err)
	}
	if err := f.database.DeleteAgentThread(f.ctx, f.crew.ID, f.space.ID, "bad id"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting a malformed id = %v", err)
	}
	if threads, _ := f.database.AgentThreads(f.ctx, f.crew.ID, f.space.ID, ""); len(threads) != 0 {
		t.Fatalf("threads left = %#v", threads)
	}
}
