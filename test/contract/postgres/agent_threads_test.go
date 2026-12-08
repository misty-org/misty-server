package db

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

type fakeAgentConnections map[string]string

func (f fakeAgentConnections) Live(userID, connectionID string) bool { return f[connectionID] == userID }

func (f fakeAgentConnections) UserLive(userID string) bool {
	for _, owner := range f {
		if owner == userID {
			return true
		}
	}
	return false
}

func (f fakeAgentConnections) Holder(connectionID string) (bool, bool) { return true, f[connectionID] != "" }

func sealedForThread(epoch uint64, body string) []byte {
	out := append([]byte("MSC1"), make([]byte, 8)...)
	binary.BigEndian.PutUint64(out[4:12], epoch)
	return append(out, body...)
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
		AgentSend{Epoch: 0, Sealed: sealedForThread(0, nonce), ClientNonce: nonce, ConnectionID: connection}, conns)
	if err != nil {
		t.Fatalf("%s sending %s: %v", user.Email, nonce, err)
	}
	return sent
}

func TestAgentThreadsAreReadOnlyByTheProjectAndAClosedThreadsMembers(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID, "i.carol": f.carol.ID}

	if _, err := f.database.AgentThreads(f.ctx, f.carol.ID, f.space.ID, f.channel.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone outside the Project listed the threads: %v", err)
	}
	if _, err := f.database.AgentThreadMessages(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, f.main.ID, 0, 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone outside the Project read the main thread: %v", err)
	}
	if _, err := f.database.SendAgentThreadMessage(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, f.main.ID,
		AgentSend{Sealed: sealedForThread(0, "hi"), ClientNonce: "c1", ConnectionID: "i.carol"}, conns); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("someone outside the Project sent to the main thread: %v", err)
	}

	for name, attempt := range map[string]AgentSend{
		"plain text":       {Sealed: []byte("in the clear, not sealed"), ClientNonce: "p1"},
		"no nonce":         {Sealed: sealedForThread(0, "hi")},
		"a future epoch":   {Epoch: 5, Sealed: sealedForThread(5, "hi"), ClientNonce: "p2"},
		"a mismatch epoch": {Epoch: 1, Sealed: sealedForThread(0, "hi"), ClientNonce: "p3"},
	} {
		_, err := f.database.SendAgentThreadMessage(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, f.main.ID, attempt, conns)
		want := ErrSpaceInvalid
		if name == "a future epoch" {
			want = ErrEpochRefused
		}
		if !errors.Is(err, want) {
			t.Errorf("sending %s = %v, want %v", name, err, want)
		}
	}

	closed, err := f.database.CreateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID,
		AgentThreadInput{Open: false, Epoch: 0, Sealed: sealedForThread(0, "Pricing audit")})
	if err != nil || closed.Open || len(closed.Members) != 1 || closed.Members[0] != f.alice.ID {
		t.Fatalf("a closed thread = %+v, %v", closed, err)
	}
	if _, err := f.database.AgentThreadMessages(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID, 0, 0); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a Project member outside the closed thread read it: %v", err)
	}
	listed, err := f.database.AgentThreads(f.ctx, f.bob.ID, f.space.ID, f.channel.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("bob lists %+v, %v; want only the main thread", listed, err)
	}
	if _, err := f.database.SetAgentThreadMember(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID, f.bob.ID, true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("bob added himself to a closed thread: %v", err)
	}
	if _, err := f.database.SetAgentThreadMember(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID, f.carol.ID, true); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("someone outside the Project was added to a closed thread: %v", err)
	}
	if _, err := f.database.SetAgentThreadMember(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID, f.bob.ID, true); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.bob, closed.ID, "b-closed", "i.bob", conns)
	if readers, err := f.database.AgentThreadReaders(f.ctx, closed.ID); err != nil || len(readers) != 2 {
		t.Fatalf("the closed thread's readers = %v, %v", readers, err)
	}
	if bytes := count(t, f.database, `SELECT COALESCE(sum(logical_bytes),0) FROM space_storage_contributions
		WHERE source_kind='agent_thread' AND source_id=$1 AND state='active'`, closed.ID); bytes == 0 {
		t.Fatal("the closed thread's sealed bytes count against no storage")
	}

	if _, err := f.database.UpdateAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID, AgentThreadPatch{Open: new(bool)}); !errors.Is(err, ErrAgentMainThread) {
		t.Fatalf("the main thread was closed: %v", err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID); !errors.Is(err, ErrAgentMainThread) {
		t.Fatalf("the main thread was deleted: %v", err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, closed.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who didn't make the thread deleted it: %v", err)
	}
	if _, err := f.database.DeleteAgentThread(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, closed.ID); err != nil {
		t.Fatal(err)
	}
	if bytes := count(t, f.database, `SELECT COALESCE(sum(logical_bytes),0) FROM space_storage_contributions
		WHERE source_kind='agent_thread' AND source_id=$1 AND state='active'`, closed.ID); bytes != 0 {
		t.Fatalf("a deleted thread still counts %d bytes", bytes)
	}
}
