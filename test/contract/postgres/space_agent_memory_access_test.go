package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func memoryScope(f rolesFixture, agentID string) AgentMemoryScope {
	return AgentMemoryScope{SpaceID: f.space.ID, AgentID: agentID}
}

func TestEachPersonKeepsAFolderOfTheAgentsMemory(t *testing.T) {
	f := newAgentFixture(t, "memory-own")
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.rest.ID, f.space.ID, "agent-rest-writer", "Writer"); err != nil {
		t.Fatal(err)
	}
	put := func(userID, agentID, name, content string) *AgentMemoryFile {
		t.Helper()
		file, err := f.database.PutAgentMemory(f.ctx, userID, memoryScope(f, agentID), "", name, content, 0)
		if err != nil {
			t.Fatalf("PutAgentMemory(%s, %s) error = %v", agentID, name, err)
		}
		return file
	}
	put(f.crew.ID, threadAgentID, "pricing.md", "Prices are in cents.")
	put(f.crew.ID, threadAgentID, AgentMemoryIndexName, "- [Pricing](pricing.md)")
	put(f.rest.ID, threadAgentID, "pricing.md", "Prices are in euros.")
	put(f.rest.ID, "agent-rest-writer", "style.md", "Short sentences.")

	files, err := f.database.AgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID))
	if err != nil || len(files) != 3 {
		t.Fatalf("Scout's memory = %#v, %v", files, err)
	}
	if files[0].Person != f.crew.ID || files[0].Name != AgentMemoryIndexName || files[2].Person != f.rest.ID {
		t.Fatalf("memory order = %#v, want the reader's folder first, its index first", files)
	}
	if files[2].Content != "Prices are in euros." || files[2].PersonName != f.rest.Username || files[2].Version != 1 {
		t.Fatalf("the other folder = %#v", files[2])
	}
	writer, err := f.database.AgentMemory(f.ctx, f.owner.ID, memoryScope(f, "agent-rest-writer"))
	if err != nil || len(writer) != 1 || writer[0].Name != "style.md" {
		t.Fatalf("Writer's memory = %#v, %v, want only its own", writer, err)
	}

	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID), "", "pricing.md", "stale", 0); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("a write that read no version over a saved file = %v, want a conflict", err)
	}
	edited, err := f.database.PutAgentMemory(f.ctx, f.owner.ID, memoryScope(f, threadAgentID), f.rest.ID, "pricing.md", "Prices are in dollars.", 1)
	if err != nil || edited.Version != 2 || edited.Person != f.rest.ID || edited.UpdatedBy != f.owner.ID {
		t.Fatalf("a member editing another's folder = %#v, %v", edited, err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID), f.rest.ID, "pricing.md", "late", 1); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("a stale write = %v, want a conflict", err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID), "", AgentMemoryIndexName); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("wiping a folder's index = %v, want refused", err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID), "", "pricing.md"); err != nil {
		t.Fatal(err)
	}
	files, _ = f.database.AgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID))
	if len(files) != 2 {
		t.Fatalf("memory after forgetting a topic = %#v", files)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, memoryScope(f, threadAgentID), "someone-else", "a.md", "x", 0); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a folder for someone outside the Space = %v", err)
	}
}

func TestAgentMemoryNamesAndSizes(t *testing.T) {
	f := newAgentFixture(t, "memory-limits")
	scope := memoryScope(f, threadAgentID)
	for _, name := range []string{"", "Notes.md", "notes.txt", "-notes.md", "../notes.md", strings.Repeat("a", 64) + ".md"} {
		if ValidAgentMemoryName(name) {
			t.Errorf("ValidAgentMemoryName(%q) = true", name)
		}
		if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, scope, "", name, "x", 0); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("PutAgentMemory(%q) = %v, want invalid", name, err)
		}
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, scope, "", "big.md", strings.Repeat("a", MaxAgentMemoryBytes+1), 0); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an oversized topic = %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, scope, "", "bytes.md", "\xff\xfe", 0); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a topic that isn't UTF-8 = %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, scope, "", "full.md", strings.Repeat("a", MaxAgentMemoryBytes), 0); err != nil {
		t.Fatalf("a topic at the limit = %v", err)
	}
	if err := f.database.DeleteAgentMemory(f.ctx, f.crew.ID, scope, "", "Bad.md"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting a malformed name = %v", err)
	}
}

func TestAgentMemoryFollowsTheAgentsAudience(t *testing.T) {
	f := newAgentFixture(t, "memory-audience")
	scope := memoryScope(f, threadAgentID)
	if _, err := f.database.PutAgentMemory(f.ctx, f.crew.ID, scope, "", "secret.md", "Only for the crew", 0); err != nil {
		t.Fatal(err)
	}
	stranger, err := f.database.CreateUser("memory-audience-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AgentMemory(f.ctx, stranger.ID, scope); err == nil {
		t.Fatal("a stranger read an agent's memory")
	}
	if _, err := f.database.AgentMemory(f.ctx, f.rest.ID, memoryScope(f, "agent-nobody")); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("memory of a missing agent = %v", err)
	}
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AgentMemory(f.ctx, f.rest.ID, scope); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member read a private agent's memory: %v", err)
	}
	if _, err := f.database.PutAgentMemory(f.ctx, f.rest.ID, scope, f.crew.ID, "secret.md", "overwritten", 1); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member wrote a private agent's memory: %v", err)
	}
	files, err := f.database.AgentMemory(f.ctx, f.crew.ID, scope)
	if err != nil || len(files) != 1 || files[0].Content != "Only for the crew" {
		t.Fatalf("the agent's person reading its memory = %#v, %v", files, err)
	}
}

func TestAgentActivityIsRecordedForMembersOnly(t *testing.T) {
	f := newAgentFixture(t, "activity")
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
