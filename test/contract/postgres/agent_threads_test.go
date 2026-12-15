package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type fakeAgentConnections map[string]string

func (f fakeAgentConnections) Live(userID, connectionID string) bool {
	return f[connectionID] == userID
}

func (f fakeAgentConnections) UserLive(userID string) bool {
	for _, owner := range f {
		if owner == userID {
			return true
		}
	}
	return false
}

func (f fakeAgentConnections) Holder(connectionID string) (bool, bool) {
	return true, f[connectionID] != ""
}

func bodyFor(text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"text": text})
	return raw
}

type agentThreadFixture struct {
	spaceAgentFixture
	ctx     context.Context
	carol   *User
	channel *SpaceConversation
	main    AgentThread
}

func newAgentThreadFixture(t *testing.T) agentThreadFixture {
	t.Helper()
	f := agentThreadFixture{spaceAgentFixture: newSpaceAgentFixture(t), ctx: context.Background()}
	carol, err := f.database.CreateUser("carol-agent-threads@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	f.carol = carol
	addTestSpaceMember(t, f.database, f.space.ID, carol.ID)
	f.channel, err = f.database.CreateSpaceChannelInCategory(f.ctx, f.alice.ID, f.space.ID, "scout", nil, nil, "agent", bobAgentID, "")
	if err != nil {
		t.Fatal(err)
	}
	threads, err := f.database.AgentThreads(f.ctx, f.bob.ID, f.space.ID, f.channel.ID)
	if err != nil || len(threads) != 1 || !threads[0].Main || !threads[0].Open {
		t.Fatalf("a new agent channel's threads = %+v, %v; want its main thread", threads, err)
	}
	f.main = threads[0]
	return f
}

func (f agentThreadFixture) send(t *testing.T, user *User, threadID, nonce, connection string, conns AgentConnections) AgentSent {
	t.Helper()
	sent, err := f.database.SendAgentThreadMessage(f.ctx, user.ID, f.space.ID, f.channel.ID, threadID,
		AgentSend{Body: bodyFor(nonce), ClientNonce: nonce, ConnectionID: connection}, conns)
	if err != nil {
		t.Fatalf("%s sending %s: %v", user.Email, nonce, err)
	}
	return sent
}

func TestAgentThreadsAreReadByWhoeverReadsTheirChannelAndAreAllOpen(t *testing.T) {
	f := newAgentThreadFixture(t)
	stranger := f.outsider(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID, "i.carol": f.carol.ID, "i.stranger": stranger.ID}

	if _, err := f.database.AgentThreads(f.ctx, stranger.ID, f.space.ID, f.channel.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside the Space listed the threads: %v", err)
	}
	if _, err := f.database.AgentThreadMessages(f.ctx, stranger.ID, f.space.ID, f.channel.ID, f.main.ID, 0, 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside the Space read the main thread: %v", err)
	}
	if _, err := f.database.SendAgentThreadMessage(f.ctx, stranger.ID, f.space.ID, f.channel.ID, f.main.ID,
		AgentSend{Body: bodyFor("hi"), ClientNonce: "s1", ConnectionID: "i.stranger"}, conns); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside the Space sent to the main thread: %v", err)
	}
	if listed, err := f.database.AgentThreads(f.ctx, f.carol.ID, f.space.ID, f.channel.ID); err != nil || len(listed) != 1 {
		t.Fatalf("a Space member outside the agent's Project lists %+v, %v; want the main thread", listed, err)
	}

	for name, attempt := range map[string]AgentSend{
		"text, not JSON": {Body: json.RawMessage("in the clear, not JSON"), ClientNonce: "p1"},
		"no body":        {ClientNonce: "p2"},
		"a null body":    {Body: json.RawMessage("null"), ClientNonce: "p3"},
		"no nonce":       {Body: bodyFor("hi")},
		"too big":        {Body: bodyFor(strings.Repeat("x", MaxAgentMessageBytes)), ClientNonce: "p4"},
	} {
		if _, err := f.database.SendAgentThreadMessage(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, f.main.ID, attempt, conns); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("sending %s = %v, want ErrSpaceInvalid", name, err)
		}
	}

	title := "  Pricing audit "
	closed, err := f.database.CreateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, AgentThreadInput{Open: false, Title: &title})
	if err != nil || !closed.Open || len(closed.Members) != 0 || closed.Title == nil || *closed.Title != "Pricing audit" ||
		closed.TitleBy == nil || *closed.TitleBy != f.alice.ID {
		t.Fatalf("a thread asked to be closed = %+v, %v; want it open with its title", closed, err)
	}
	if stored := text(t, f.database, `SELECT title FROM space_agent_threads WHERE id=$1`, closed.ID); stored != "Pricing audit" {
		t.Fatalf("the stored title = %q, want plain text", stored)
	}
	renamed := "Pricing audit, round two"
	if updated, err := f.database.UpdateAgentThread(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID, AgentThreadPatch{Title: &renamed}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who didn't make the thread renamed it: %+v, %v", updated, err)
	}
	if updated, err := f.database.UpdateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID, AgentThreadPatch{Title: &renamed}); err != nil ||
		updated.Title == nil || *updated.Title != renamed {
		t.Fatalf("renaming the thread = %+v, %v", updated, err)
	}
	long := strings.Repeat("t", MaxAgentTitleRunes+1)
	if _, err := f.database.UpdateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID, AgentThreadPatch{Title: &long}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a title too long = %v", err)
	}
	if _, err := f.database.AgentThreadMessages(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID, 0, 0); err != nil {
		t.Fatalf("a member who reads the channel couldn't read its thread: %v", err)
	}
	listed, err := f.database.AgentThreads(f.ctx, f.bob.ID, f.space.ID, f.channel.ID)
	if err != nil || len(listed) != 2 {
		t.Fatalf("bob lists %+v, %v; want both threads", listed, err)
	}
	if _, err := f.database.SetAgentThreadMember(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID, f.bob.ID, true); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a thread took a member of its own: %v", err)
	}
	f.send(t, f.bob, closed.ID, "b-closed", "i.bob", conns)
	stored := text(t, f.database, `SELECT encode(body,'escape') FROM space_agent_messages WHERE thread_id=$1`, closed.ID)
	if stored == "" || strings.Contains(stored, "b-closed") {
		t.Fatalf("a message is kept as %q, want it encrypted at rest", stored)
	}
	if read, err := f.database.AgentThreadMessages(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, closed.ID, 0, 0); err != nil || len(read) != 1 ||
		string(read[0].Body) != string(bodyFor("b-closed")) {
		t.Fatalf("reading the message back = %+v, %v", read, err)
	}
	if readers, err := f.database.AgentThreadReaders(f.ctx, closed.ID); err != nil || len(readers) != 3 {
		t.Fatalf("the thread's readers = %v, %v; want everyone who reads the channel", readers, err)
	}
	if bytes := count(t, f.database, `SELECT COALESCE(sum(logical_bytes),0) FROM space_storage_contributions
		WHERE source_kind='agent_thread' AND source_id=$1 AND state='active'`, closed.ID); bytes == 0 {
		t.Fatal("the thread's bytes count against no storage")
	}

	if _, err := f.database.DeleteAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID); !errors.Is(err, ErrAgentMainThread) {
		t.Fatalf("the main thread was deleted: %v", err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who didn't make the thread deleted it: %v", err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID); !errors.Is(err, ErrAgentThreadBusy) {
		t.Fatalf("admin deleted another member's active run: %v", err)
	}
	if _, err := f.database.ReleaseAgentLease(f.ctx, closed.ID, "i.bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID); err != nil {
		t.Fatal(err)
	}
	if bytes := count(t, f.database, `SELECT COALESCE(sum(logical_bytes),0) FROM space_storage_contributions
		WHERE source_kind='agent_thread' AND source_id=$1 AND state='active'`, closed.ID); bytes != 0 {
		t.Fatalf("a deleted thread still counts %d bytes", bytes)
	}
}
