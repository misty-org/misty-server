package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentQueueOrder(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.alice": f.alice.ID, "i.bob": f.bob.ID}
	thread := f.main.ID
	f.send(t, f.bob, thread, "running", "i.bob", conns)
	first := f.send(t, f.alice, thread, "first", "i.alice", conns).Queued
	second := f.send(t, f.alice, thread, "second", "i.alice", conns).Queued
	third := f.send(t, f.alice, thread, "third", "i.alice", conns).Queued
	other := f.send(t, f.bob, thread, "other", "i.bob", conns).Queued
	last := f.send(t, f.alice, thread, "last", "i.alice", conns).Queued
	positions := []int64{first.Position, second.Position, third.Position, other.Position, last.Position}
	check := func(want ...*AgentQueueEntry) []AgentQueueEntry {
		t.Helper()
		got, err := f.database.AgentThreadQueue(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread)
		if err != nil || len(got) != len(want) {
			t.Fatalf("queue length %v, %v", len(got), err)
		}
		for i, expected := range want {
			row := got[i]
			if row.ID != expected.ID || row.Position != positions[i] || row.ClientNonce != expected.ClientNonce ||
				string(row.Body) != string(expected.Body) || row.EditedAt != nil || row.SenderUserID != expected.SenderUserID {
				t.Fatalf("row %d: got %+v, wanted %q at %d", i, row, expected.ID, positions[i])
			}
		}
		return got
	}
	move := func(sender string, a, b *AgentQueueEntry, want error) {
		t.Helper()
		err := f.database.ReorderAgentQueueEntry(f.ctx, sender, f.space.ID, f.channel.ID, thread, a.ID, AgentQueueOrder{
			Position: a.Position, DestinationID: b.ID, DestinationPosition: b.Position,
		})
		if !errors.Is(err, want) {
			t.Fatalf("move %s to %s: %v, want %v", a.ClientNonce, b.ClientNonce, err, want)
		}
	}
	move(f.bob.ID, first, second, ErrSpaceForbidden)
	move(f.alice.ID, last, first, ErrSpaceForbidden)
	move(f.alice.ID, first, first, ErrSpaceInvalid)
	check(first, second, third, other, last)
	move(f.alice.ID, third, first, nil)
	move(f.alice.ID, third, first, ErrAgentRequestStale)
	got := check(third, first, second, other, last)
	move(f.alice.ID, &got[0], &got[1], nil)
	got = check(first, third, second, other, last)
	move(f.alice.ID, &got[2], &got[1], nil)
	check(first, second, third, other, last)
	move(f.alice.ID, first, third, nil)
	check(second, third, first, other, last)
	if events := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next' AND payload->>'entry_id'=$1`, second.ID); events != 0 {
		t.Fatal("moving a message tried to run it")
	}
	if released, err := f.database.ReleaseAgentLease(f.ctx, thread, "i.bob"); err != nil || !released {
		t.Fatalf("lease changed on reorder: %v", err)
	}
	claim := func(entry *AgentQueueEntry) (AgentSent, error) {
		return f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry.ID, AgentClaim{ConnectionID: "i.alice"}, conns)
	}
	if _, err := claim(first); !errors.Is(err, ErrAgentNotNext) {
		t.Fatalf("claim by old head: %v", err)
	}
	if sent, err := claim(second); err != nil || !sent.Lease || sent.Message == nil || sent.Message.ClientNonce != second.ClientNonce {
		t.Fatalf("claiming promoted message: %+v, %v", sent, err)
	}
}
