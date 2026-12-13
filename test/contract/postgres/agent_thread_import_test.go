package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAThreadMadeForAnImportTakesItsMessagesUntilItIsDone(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID}

	title := "Moved from this computer"
	thread, err := f.database.CreateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID,
		AgentThreadInput{Open: true, Imported: true, Title: &title})
	if err != nil || !thread.Open || !thread.Imported || !thread.Importing {
		t.Fatalf("a thread made for an import = %+v, %v; want it open and importing", thread, err)
	}

	if err := f.database.TakeAgentImportLease(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread.ID, "i.alice", conns); err != nil {
		t.Fatalf("its maker taking the import lease: %v", err)
	}
	if err := f.database.TakeAgentImportLease(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread.ID, "i.bob", conns); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone else taking the import lease = %v, want ErrSpaceForbidden", err)
	}

	at := time.Now().UTC().Add(-time.Hour)
	items := []AgentImportItem{
		{Kind: "person", Nonce: "local-1", Body: bodyFor("first question"), CreatedAt: at},
		{Kind: "agent", Nonce: "local-2", Body: bodyFor("first answer"), CreatedAt: at.Add(time.Minute)},
	}
	imported, err := f.database.ImportAgentThreadMessages(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread.ID, items, "i.alice", conns)
	if err != nil || len(imported.Messages) != 2 || !imported.Lease {
		t.Fatalf("importing two messages = %+v, %v", imported, err)
	}
	again, err := f.database.ImportAgentThreadMessages(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread.ID, items, "i.alice", conns)
	if err != nil || len(again.Messages) != 2 || again.Messages[0].ID != imported.Messages[0].ID || again.LastSeq != imported.LastSeq {
		t.Fatalf("importing the same messages again = %+v, %v; want the ones already stored", again, err)
	}

	done, _, err := f.database.FinishAgentThreadImport(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread.ID)
	if err != nil || done.Importing || !done.Imported {
		t.Fatalf("finishing the import = %+v, %v", done, err)
	}
	messages, err := f.database.AgentThreadMessages(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread.ID, 0, 0)
	if err != nil || len(messages) != 2 || messages[1].Kind != "person" || messages[0].Kind != "agent" ||
		messages[0].ReplyTo == nil || *messages[0].ReplyTo != messages[1].ID {
		t.Fatalf("the imported thread reads %+v, %v", messages, err)
	}

	if _, err := f.database.ImportAgentThreadMessages(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread.ID, items, "", conns); !errors.Is(err, ErrAgentNotImporting) {
		t.Fatalf("importing after the import is done = %v, want ErrAgentNotImporting", err)
	}
	if _, err := f.database.ImportAgentThreadMessages(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID, items, "", conns); !errors.Is(err, ErrAgentNotImporting) &&
		!errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("importing into a thread not made for one = %v", err)
	}
}
