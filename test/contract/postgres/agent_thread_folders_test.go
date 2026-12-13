package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAThreadFolderKeepsPlainChunksAndItsManifestEncryptedAtRest(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID, "i.alice": f.alice.ID}
	thread := f.main.ID
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	hash := strings.Repeat("ab", 32)

	if _, err := f.database.PrepareAgentChunk(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, hash, "i.alice", 1); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("someone without the run prepared a chunk: %v", err)
	}
	for _, size := range []int64{0, MaxAgentChunkBytes + 1} {
		if _, err := f.database.PrepareAgentChunk(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, hash, "i.bob", size); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("a chunk of %d bytes = %v", size, err)
		}
	}
	if held, err := f.database.PrepareAgentChunk(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, hash, "i.bob", 1); err != nil || held {
		t.Fatalf("a one-byte chunk = %v, %v", held, err)
	}
	if stored, err := f.database.RecordAgentChunk(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, hash, "i.bob", NewAgentChunkObjectKey(), 1); err != nil || !stored {
		t.Fatalf("recording the chunk = %v, %v", stored, err)
	}

	manifest := bodyFor("a.txt " + hash)
	write := AgentFolderWrite{Version: 1, Expected: 0, Body: manifest, Chunks: []string{hash}, TurnNonce: "turn-1", ConnectionID: "i.bob"}
	for name, bad := range map[string]func(*AgentFolderWrite){
		"text, not JSON": func(w *AgentFolderWrite) { w.Body = []byte("a.txt") },
		"no body":        func(w *AgentFolderWrite) { w.Body = nil },
		"a missing chunk": func(w *AgentFolderWrite) {
			w.Chunks = []string{strings.Repeat("cd", 32)}
		},
	} {
		attempt := write
		bad(&attempt)
		_, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, attempt)
		var missing AgentChunksMissingError
		if name == "a missing chunk" {
			if !errors.As(err, &missing) || len(missing.Missing) != 1 {
				t.Fatalf("a manifest with %s = %v", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("a manifest with %s = %v", name, err)
		}
	}
	if version, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); err != nil || version != 1 {
		t.Fatalf("the first manifest = %d, %v", version, err)
	}
	if version, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); err != nil || version != 1 {
		t.Fatalf("the same manifest again = %d, %v", version, err)
	}
	changed := write
	changed.Body = bodyFor("b.txt " + hash)
	var stale AgentFolderStaleError
	if _, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, changed); !errors.As(err, &stale) || stale.Version != 1 {
		t.Fatalf("another manifest from the same version = %v", err)
	}
	stored := text(t, f.database, `SELECT encode(body,'escape') FROM space_agent_thread_manifests WHERE thread_id=$1 AND version=1`, thread)
	if strings.Contains(stored, hash) || strings.Contains(stored, "a.txt") {
		t.Fatalf("the manifest is kept as %q, want it encrypted at rest", stored)
	}
	read, err := f.database.AgentFolder(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread, 0)
	if err != nil || read.Version != 1 || string(read.Body) != string(manifest) {
		t.Fatalf("the folder read back = %+v, %v", read, err)
	}
	if size := count(t, f.database, `SELECT byte_size FROM space_agent_thread_chunks WHERE thread_id=$1`, thread); size != 1 {
		t.Fatalf("the chunk is kept as %d bytes", size)
	}
}

func TestAQueuedMessageIsEditedAsPlainJSONAndKeptEncrypted(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID, "i.alice": f.alice.ID}
	thread := f.main.ID
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	waiting := f.send(t, f.alice, thread, "alice-1", "i.alice", conns)
	if waiting.Queued == nil || string(waiting.Queued.Body) != string(bodyFor("alice-1")) {
		t.Fatalf("the queued message = %+v", waiting)
	}
	if _, err := f.database.EditAgentQueueEntry(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID, bodyFor("not mine")); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone else edited the queued message: %v", err)
	}
	if _, err := f.database.EditAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID, []byte("plain")); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an edit that isn't JSON = %v", err)
	}
	edited, err := f.database.EditAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID, bodyFor("alice-1, edited"))
	if err != nil || string(edited.Body) != string(bodyFor("alice-1, edited")) || edited.EditedAt == nil {
		t.Fatalf("editing the queued message = %+v, %v", edited, err)
	}
	if stored := text(t, f.database, `SELECT encode(body,'escape') FROM space_agent_queue WHERE id=$1`, waiting.Queued.ID); strings.Contains(stored, "edited") {
		t.Fatalf("the queued message is kept as %q, want it encrypted at rest", stored)
	}
	queue, err := f.database.AgentThreadQueue(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread)
	if err != nil || len(queue) != 1 || string(queue[0].Body) != string(bodyFor("alice-1, edited")) {
		t.Fatalf("the queue = %+v, %v", queue, err)
	}
}

func TestAgentsInAProjectMailEachOtherInPlainWords(t *testing.T) {
	f := newAgentThreadFixture(t)
	project := text(t, f.database, `SELECT project_id FROM space_agents WHERE space_id=$1 AND agent_id=$2`, f.space.ID, bobAgentID)
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.bob.ID, f.space.ID, "agent-mail-reviewer", "Reviewer"); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"nothing": "", "blank": "   ", "too long": strings.Repeat("x", MaxMailBodyRunes+1), "a zero byte": "a\x00b"} {
		if _, err := f.database.SendAgentMessage(f.ctx, f.bob.ID, project, bobAgentID, "agent-mail-reviewer", body, nil); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("a note with %s = %v", name, err)
		}
	}
	sent, err := f.database.SendAgentMessage(f.ctx, f.bob.ID, project, bobAgentID, "agent-mail-reviewer", "Please check the sources in plan.md", nil)
	if err != nil || sent.Body != "Please check the sources in plan.md" || sent.FromUserID != f.bob.ID || sent.Hop != 0 {
		t.Fatalf("SendAgentMessage() = %+v, %v", sent, err)
	}
	answer, err := f.database.SendAgentMessage(f.ctx, f.bob.ID, project, "agent-mail-reviewer", bobAgentID, "Done", &sent.ID)
	if err != nil || answer.Hop != 1 {
		t.Fatalf("an answer = %+v, %v", answer, err)
	}
	inbox, err := f.database.AgentMailbox(f.ctx, f.alice.ID, project, "agent-mail-reviewer", 0)
	if err != nil || len(inbox) != 2 || inbox[0].Body != sent.Body || inbox[1].Body != "Done" {
		t.Fatalf("the reviewer's mailbox = %+v, %v", inbox, err)
	}
	if _, err := f.database.AgentMailbox(f.ctx, f.carol.ID, project, "agent-mail-reviewer", 0); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project read its mailbox: %v", err)
	}
	if kept := count(t, f.database, `SELECT count(*) FROM project_agent_messages WHERE project_id=$1 AND body=$2`, project, sent.Body); kept != 1 {
		t.Fatalf("the note is kept %d times as plain text", kept)
	}
}
