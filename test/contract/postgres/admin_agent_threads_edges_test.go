package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAdminAThreadContinuedFromAnotherSaysSo(t *testing.T) {
	f := newAgentThreadFixture(t, "admin-thread-continued")
	f.putThread(t, f.crew.ID, "first", "First", "resting")
	from := "first"
	second, err := f.database.PutAgentThread(f.ctx, AgentThreadInput{UserID: f.crew.ID, SpaceID: f.space.ID, ThreadID: "second",
		AgentID: threadAgentID, Title: "Second", State: "working", ContinuedFrom: &from})
	if err != nil || second.ContinuedFrom == nil || *second.ContinuedFrom != "first" {
		t.Fatalf("the continued thread = %#v, %v", second, err)
	}
	threads, err := f.database.AgentThreads(f.ctx, f.rest.ID, f.space.ID, threadAgentID)
	if err != nil || len(threads) != 2 {
		t.Fatalf("a member's list = %#v, %v", threads, err)
	}
	for _, thread := range threads {
		switch thread.ID {
		case "second":
			if thread.ContinuedFrom == nil || *thread.ContinuedFrom != "first" {
				t.Fatalf("listed second thread = %#v", thread)
			}
		case "first":
			if thread.ContinuedFrom != nil {
				t.Fatalf("listed first thread = %#v", thread)
			}
		}
	}
}

func TestAdminReadingPastTheLastEntryGivesNothing(t *testing.T) {
	f := newAgentThreadFixture(t, "admin-thread-tail")
	f.putThread(t, f.crew.ID, "tail", "Tail", "working")
	thread, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "tail",
		[]AgentThreadEntryInput{{Key: "ask-1", Kind: "ask", Body: "Go"}})
	if err != nil || thread.Entries != 1 {
		t.Fatalf("writing an entry = %#v, %v", thread, err)
	}
	entries, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "tail", 0)
	if err != nil || len(entries) != 1 {
		t.Fatalf("all entries = %#v, %v", entries, err)
	}
	after, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "tail", entries[0].Seq)
	if err != nil || after == nil || len(after) != 0 {
		t.Fatalf("entries after the last = %#v, %v, want an empty list", after, err)
	}
	if _, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "no-such-thread", 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("reading a thread that isn't there = %v, want ErrSpaceNotFound", err)
	}
}

func TestAdminStrangersTouchNoAgentThread(t *testing.T) {
	f := newAgentThreadFixture(t, "admin-thread-stranger")
	f.putThread(t, f.crew.ID, "guarded", "Guarded", "working")
	if _, err := f.database.PutAgentThreadEntries(f.ctx, f.crew.ID, f.space.ID, "guarded",
		[]AgentThreadEntryInput{{Key: "ask-1", Kind: "ask", Body: "Go"}}); err != nil {
		t.Fatal(err)
	}
	stranger, err := f.database.CreateUser("admin-thread-stranger-out@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"writing entries": func() error {
			_, err := f.database.PutAgentThreadEntries(f.ctx, stranger.ID, f.space.ID, "guarded",
				[]AgentThreadEntryInput{{Key: "ask-2", Kind: "ask", Body: "Let me in"}})
			return err
		},
		"deleting": func() error {
			return f.database.DeleteAgentThread(f.ctx, stranger.ID, f.space.ID, "guarded")
		},
		"reading": func() error {
			_, err := f.database.AgentThreadEntries(f.ctx, stranger.ID, f.space.ID, "guarded", 0)
			return err
		},
		"reacting": func() error {
			return f.database.SetAgentThreadReaction(f.ctx, stranger.ID, f.space.ID, "guarded", "ask-1", "👍", true)
		},
		"listing": func() error {
			_, err := f.database.AgentThreads(f.ctx, stranger.ID, f.space.ID, "")
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("a stranger %s = %v, want ErrSpaceForbidden", name, err)
		}
	}
	entries, err := f.database.AgentThreadEntries(f.ctx, f.rest.ID, f.space.ID, "guarded", 0)
	if err != nil || len(entries) != 1 || len(entries[0].Reactions) != 0 {
		t.Fatalf("entries after a stranger's tries = %#v, %v", entries, err)
	}
}
