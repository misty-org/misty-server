package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestEachAgentKeepsItsOwnMemory(t *testing.T) {
	f := newAgentThreadFixture(t, "memory-own")
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.rest.ID, f.space.ID, "agent-rest-writer", "Writer"); err != nil {
		t.Fatal(err)
	}
	put := func(userID, agentID, name, content string) {
		t.Helper()
		if _, err := f.database.PutAgentMemory(f.ctx, userID, f.space.ID, agentID, name, content); err != nil {
			t.Fatalf("PutAgentMemory(%s, %s) error = %v", agentID, name, err)
		}
	}
	put(f.crew.ID, threadAgentID, "pricing.md", "Prices are in cents.")
	put(f.crew.ID, threadAgentID, AgentMemoryIndexName, "- [Pricing](pricing.md)")
	put(f.rest.ID, threadAgentID, "about-launch.md", "Launch is in May.")
	put(f.rest.ID, "agent-rest-writer", "style.md", "Short sentences.")

	files, err := f.database.AgentMemory(f.ctx, f.owner.ID, f.space.ID, threadAgentID)
	if err != nil || len(files) != 3 {
		t.Fatalf("Scout's memory = %#v, %v", files, err)
	}
	if files[0].Name != AgentMemoryIndexName || files[1].Name != "about-launch.md" || files[2].Name != "pricing.md" {
		t.Fatalf("memory order = %s, %s, %s, want the index first", files[0].Name, files[1].Name, files[2].Name)
	}
	if files[1].UpdatedBy != f.rest.ID || files[2].Content != "Prices are in cents." {
		t.Fatalf("memory files = %#v", files)
	}
	writer, err := f.database.AgentMemory(f.ctx, f.owner.ID, f.space.ID, "agent-rest-writer")
	if err != nil || len(writer) != 1 || writer[0].Name != "style.md" {
		t.Fatalf("Writer's memory = %#v, %v, want only its own", writer, err)
	}

	first := files[2].UpdatedAt
	updated, err := f.database.PutAgentMemory(f.ctx, f.owner.ID, f.space.ID, threadAgentID, "pricing.md", "Prices are in euros.")
	if err != nil || updated.UpdatedBy != f.owner.ID || updated.UpdatedAt.Before(first) {
		t.Fatalf("rewriting a topic = %#v, %v", updated, err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "about-launch.md"); err != nil {
		t.Fatal(err)
	}
	files, _ = f.database.AgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID)
	if len(files) != 2 || files[1].Content != "Prices are in euros." {
		t.Fatalf("memory after a rewrite and a delete = %#v", files)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "about-launch.md"); err != nil {
		t.Fatalf("deleting a missing topic again = %v", err)
	}
}

func TestAgentMemoryNamesAndSizes(t *testing.T) {
	f := newAgentThreadFixture(t, "memory-limits")
	for _, name := range []string{"", "Notes.md", "notes.txt", "-notes.md", "../notes.md", strings.Repeat("a", 64) + ".md"} {
		if ValidAgentMemoryName(name) {
			t.Errorf("ValidAgentMemoryName(%q) = true", name)
		}
		if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, name, "x"); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("PutAgentMemory(%q) = %v, want invalid", name, err)
		}
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "big.md", strings.Repeat("a", MaxAgentMemoryBytes+1)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an oversized topic = %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "bytes.md", "\xff\xfe"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a topic that isn't UTF-8 = %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "full.md", strings.Repeat("a", MaxAgentMemoryBytes)); err != nil {
		t.Fatalf("a topic at the limit = %v", err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "Bad.md"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting a malformed name = %v", err)
	}
}

func TestAgentMemoryFollowsTheAgentsAudience(t *testing.T) {
	f := newAgentThreadFixture(t, "memory-audience")
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID, "secret.md", "Only for the crew"); err != nil {
		t.Fatal(err)
	}
	stranger, err := f.database.CreateUser("memory-audience-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AgentMemory(f.ctx, stranger.ID, f.space.ID, threadAgentID); err == nil {
		t.Fatal("a stranger read an agent's memory")
	}
	if _, err := f.database.AgentMemory(f.ctx, f.rest.ID, f.space.ID, "agent-nobody"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("memory of a missing agent = %v", err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AgentMemory(f.ctx, f.rest.ID, f.space.ID, threadAgentID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member read a private agent's memory: %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.rest.ID, f.space.ID, threadAgentID, "secret.md", "overwritten"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member wrote a private agent's memory: %v", err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.rest.ID, f.space.ID, threadAgentID, "secret.md"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member deleted a private agent's memory: %v", err)
	}
	files, err := f.database.AgentMemory(f.ctx, f.crew.ID, f.space.ID, threadAgentID)
	if err != nil || len(files) != 1 || files[0].Content != "Only for the crew" {
		t.Fatalf("the agent's person reading its memory = %#v, %v", files, err)
	}
}

func TestAgentActivityIsRecordedForMembersOnly(t *testing.T) {
	f := newAgentThreadFixture(t, "activity")
	record := func(userID, state, doing string) error {
		return f.database.RecordAgentActivity(f.ctx, userID, f.space.ID, threadAgentID, "Scout", state, doing)
	}
	for _, step := range [][2]string{{"working", "reading"}, {"waiting", "asking"}, {"resting", ""}} {
		if err := record(f.crew.ID, step[0], step[1]); err != nil {
			t.Fatalf("RecordAgentActivity(%s) error = %v", step[0], err)
		}
	}
	stranger, err := f.database.CreateUser("activity-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := record(stranger.ID, "working", "writing"); err == nil {
		t.Fatal("a stranger recorded activity in the Space")
	}
	if _, err := f.database.ListAgentActivity(f.ctx, stranger.ID, f.space.ID, 10); err == nil {
		t.Fatal("a stranger read the Space's agent activity")
	}
	lines, err := f.database.ListAgentActivity(f.ctx, f.rest.ID, f.space.ID, 0)
	if err != nil || len(lines) != 3 {
		t.Fatalf("activity = %#v, %v", lines, err)
	}
	if lines[0].State != "resting" || lines[2].State != "working" || lines[2].Doing != "reading" ||
		lines[0].UserID != f.crew.ID || lines[0].AgentID != threadAgentID || lines[0].Name != "Scout" || lines[0].ID <= lines[1].ID {
		t.Fatalf("activity lines = %#v, want newest first", lines)
	}
	if latest, err := f.database.ListAgentActivity(f.ctx, f.rest.ID, f.space.ID, 1); err != nil || len(latest) != 1 || latest[0].State != "resting" {
		t.Fatalf("latest activity = %#v, %v", latest, err)
	}
}
