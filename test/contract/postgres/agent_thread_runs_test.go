package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestOneTurnRunsAtATimeAndTheQueueWaitsForIt(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID}
	thread := f.main.ID

	first := f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	if !first.Lease || first.Message == nil || first.Message.ClientNonce != "bob-1" || first.Queued != nil {
		t.Fatalf("the first message = %+v; want it sent with the run", first)
	}
	if again := f.send(t, f.bob, thread, "bob-1", "i.bob", conns); again.Message == nil || again.Message.ID != first.Message.ID || !again.Lease {
		t.Fatalf("sending the same nonce again = %+v", again)
	}
	waiting := f.send(t, f.alice, thread, "alice-1", "i.alice", conns)
	if waiting.Lease || waiting.Message != nil || waiting.Queued == nil || waiting.Queued.ClientNonce != "alice-1" {
		t.Fatalf("a message sent during a turn = %+v; want it queued", waiting)
	}
	if again := f.send(t, f.alice, thread, "alice-1", "i.alice", conns); again.Queued == nil || again.Queued.ID != waiting.Queued.ID {
		t.Fatalf("queueing the same nonce again = %+v", again)
	}

	turn := AgentTurn{Body: bodyFor("the reply and its steps"), TurnNonce: "turn-1", ConnectionID: "i.alice"}
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, turn); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("someone without the run stored a turn: %v", err)
	}
	turn.ConnectionID = "i.bob-phone"
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("the runner's other connection stored a turn: %v", err)
	}
	turn.ConnectionID = "i.bob"
	stored, released, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, turn)
	if err != nil || released || stored.Kind != "agent" || stored.TurnNonce != "turn-1" || stored.ReplyTo == nil || *stored.ReplyTo != first.Message.ID {
		t.Fatalf("the turn = %+v, released %v, %v", stored, released, err)
	}
	if _, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, AgentTurn{Body: bodyFor("x"),
		TurnNonce: "turn-2", ConnectionID: "i.bob"}); !errors.Is(err, ErrAgentTurnStored) {
		t.Fatalf("a run stored a second turn: %v", err)
	}

	if runner, err := f.database.AnswerAgentRequest(f.ctx, f.bob.ID, thread); err != nil || runner != "i.bob" {
		t.Fatalf("the sender's answer reached %q, %v; want the runner's connection", runner, err)
	}
	if runner, err := f.database.AnswerAgentRequest(f.ctx, f.alice.ID, thread); !errors.Is(err, ErrSpaceForbidden) || runner != "" {
		t.Fatalf("a member who may approve agent actions answered to %q, %v", runner, err)
	}
	if _, err := f.database.AnswerAgentRequest(f.ctx, f.carol.ID, thread); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member without Approve agent actions answered a card: %v", err)
	}
	if _, err := f.database.StopAgentTurn(f.ctx, f.alice.ID, thread); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone other than the turn's sender stopped it: %v", err)
	}
	stopper, err := f.database.StopAgentTurn(f.ctx, f.bob.ID, thread)
	if err != nil || stopper != "i.bob" {
		t.Fatalf("Stop reached %q, %v; want the runner's connection", stopper, err)
	}
	turn.Body, turn.Done = bodyFor("the reply, stopped"), true
	grown, released, err := f.database.UpdateAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, stored.ID, turn)
	if err != nil || !released || grown.StoppedBy == nil || *grown.StoppedBy != f.bob.ID || grown.EditedAt == nil {
		t.Fatalf("the finished turn = %+v, released %v, %v", grown, released, err)
	}
	if held := count(t, f.database, `SELECT count(*) FROM space_agent_leases WHERE thread_id=$1`, thread); held != 0 {
		t.Fatal("the run outlived its last turn")
	}
	if next := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next'
		AND payload->>'entry_id'=$1`, waiting.Queued.ID); next != 1 {
		t.Fatalf("queue_next for the waiting message was told %d times", next)
	}

	delete(conns, "i.alice")
	conns["i.alice-laptop"] = f.alice.ID
	if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID,
		AgentClaim{ConnectionID: "i.bob"}, conns); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone took over a message whose sender is online: %v", err)
	}
	delete(conns, "i.alice-laptop")
	if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID,
		AgentClaim{ConnectionID: "i.bob"}, conns); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("offline sender's prompt was taken over: %v", err)
	}
	conns["i.alice-laptop"] = f.alice.ID
	claimed, err := f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, waiting.Queued.ID,
		AgentClaim{ConnectionID: "i.alice-laptop"}, conns)
	if err != nil || !claimed.Lease || claimed.Message.SenderUserID != f.alice.ID || claimed.Message.ClientNonce != "alice-1" ||
		string(claimed.Message.Body) != string(bodyFor("alice-1")) {
		t.Fatalf("Run it here = %+v, %v", claimed, err)
	}
	if queued := count(t, f.database, `SELECT count(*) FROM space_agent_queue WHERE thread_id=$1`, thread); queued != 0 {
		t.Fatalf("%d messages still wait after the claim", queued)
	}
	if _, err := f.database.StopAgentTurn(f.ctx, f.carol.ID, thread); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who neither sent nor runs the turn stopped it: %v", err)
	}
	if stopper, err := f.database.StopAgentTurn(f.ctx, f.alice.ID, thread); err != nil || stopper != "i.alice-laptop" {
		t.Fatalf("the sender of a queued turn stopping it reached %q, %v", stopper, err)
	}

	conns["i.alice"] = f.alice.ID
	behind := f.send(t, f.alice, thread, "alice-2", "i.alice", conns)
	if behind.Queued == nil {
		t.Fatalf("a message sent during the claimed run = %+v", behind)
	}
	if released, err := f.database.ReleaseAgentLease(f.ctx, thread, "i.alice-laptop"); err != nil || !released {
		t.Fatalf("closing the runner's connection released %v, %v", released, err)
	}
	if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, behind.Queued.ID,
		AgentClaim{ConnectionID: "i.nowhere"}, conns); !errors.Is(err, ErrAgentNoConnection) {
		t.Fatalf("a claim from a connection that isn't live: %v", err)
	}
	if mine, err := f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, behind.Queued.ID,
		AgentClaim{Body: bodyFor("alice-2, edited"), ConnectionID: "i.alice"}, conns); err != nil || !mine.Lease ||
		string(mine.Message.Body) != string(bodyFor("alice-2, edited")) {
		t.Fatalf("the sender claiming her own message = %+v, %v", mine, err)
	}

	delete(conns, "i.alice")
	if after := f.send(t, f.bob, thread, "bob-2", "i.bob", conns); after.Queued != nil || !after.Lease {
		t.Fatalf("a send after the runner's connection went = %+v; want the stale run cleared and a new one", after)
	}
}

func TestTheSessionMovesOnOnlyFromTheVersionItWasRead(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID}
	thread := f.main.ID
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)

	write := AgentSessionWrite{Body: bodyFor("session one"), Version: 1, Expected: 0, ConnectionID: "i.alice"}
	if _, err := f.database.PutAgentThreadSession(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, write); !errors.Is(err, ErrAgentNotRunner) {
		t.Fatalf("someone without the run wrote the session: %v", err)
	}
	write.ConnectionID = "i.bob"
	if version, err := f.database.PutAgentThreadSession(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); err != nil || version != 1 {
		t.Fatalf("the first session = %d, %v", version, err)
	}
	var stale AgentSessionStaleError
	if _, err := f.database.PutAgentThreadSession(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); !errors.As(err, &stale) || stale.Version != 1 {
		t.Fatalf("a session written from an old version = %v", err)
	}
	write.Version, write.Expected = 3, 1
	if _, err := f.database.PutAgentThreadSession(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a session that skips a version = %v", err)
	}
	write.Version, write.Body = 2, bodyFor("session two")
	if version, err := f.database.PutAgentThreadSession(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); err != nil || version != 2 {
		t.Fatalf("the next session = %d, %v", version, err)
	}
	session, err := f.database.AgentThreadSession(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread)
	if err != nil || session.Version != 2 || string(session.Body) != string(bodyFor("session two")) {
		t.Fatalf("the session read back = %+v, %v", session, err)
	}
	if stored := text(t, f.database, `SELECT encode(session_state,'escape') FROM space_agent_threads WHERE id=$1`, thread); strings.Contains(stored, "session two") {
		t.Fatalf("the session is kept as %q, want it encrypted at rest", stored)
	}
	if admin, err := f.database.AgentThreadSession(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread); err != nil || admin.Body != nil {
		t.Fatalf("admin accessed another sender’s session: %v", err)
	}
	if read, err := f.database.AgentThreadSession(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, thread); err != nil || read.Version != 2 || read.Body != nil {
		t.Fatalf("a member who reads the channel read the session = %+v, %v", read, err)
	}
	if _, err := f.database.AgentThreadSession(f.ctx, f.outsider(t).ID, f.space.ID, f.channel.ID, thread); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone outside the Space read the session: %v", err)
	}
}
