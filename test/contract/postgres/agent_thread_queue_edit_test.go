package db

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestQueueEditHoldProtectsTheDraftUntilSaveReleaseOrExpiry(t *testing.T) {
	for _, finish := range []string{"save", "release", "expire", "legacy"} {
		t.Run(finish, func(t *testing.T) {
			f := newAgentThreadFixture(t)
			conns := fakeAgentConnections{"i.bob": f.bob.ID, "i.alice": f.alice.ID}
			thread := f.main.ID
			f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
			pending := f.send(t, f.alice, thread, "alice-1", "i.alice", conns).Queued
			if pending == nil || len(pending.Revision) != 64 {
				t.Fatalf("initial queued turn has no revision")
			}
			entry := pending.ID
			first := AgentQueueEdit{EditID: uuid.NewString(), ExpectedRevision: pending.Revision}
			second := AgentQueueEdit{EditID: uuid.NewString(), ExpectedRevision: pending.Revision}
			action := func(user string, edit AgentQueueEdit, op string) (string, error) {
				return f.database.AgentQueueEditHold(f.ctx, user, f.space.ID, f.channel.ID, thread, entry, op, edit)
			}
			expect := func(edit AgentQueueEdit, op, want string) {
				t.Helper()
				if got, err := action(f.alice.ID, edit, op); err != nil || got != want {
					t.Fatalf("%s = %q, %v, wanted %q", op, got, err, want)
				}
			}
			next := func(want int64) {
				t.Helper()
				n := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next' AND payload->>'entry_id'=$1`, entry)
				if n != want {
					t.Fatalf("got %d queue notifications, want %d", n, want)
				}
			}
			save := func(edit AgentQueueEdit) (*AgentQueueEntry, error) {
				return f.database.EditAgentQueueEntryWithHold(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry, bodyFor("updated"), edit)
			}
			claim := func(revision string) (AgentSent, error) {
				return f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry, AgentClaim{ConnectionID: "i.alice", ExpectedRevision: revision}, conns)
			}
			if _, err := action(f.bob.ID, first, "acquire"); !errors.Is(err, ErrSpaceForbidden) {
				t.Fatalf("wrong owner: %v", err)
			}
			expect(first, "acquire", "held")
			expect(first, "renew", "held")
			expect(second, "acquire", "busy")
			nextRow := f.send(t, f.alice, thread, "alice-2", "i.alice", conns).Queued
			if nextRow == nil {
				t.Fatal("missing second queued prompt")
			}
			order := AgentQueueOrder{Position: nextRow.Position, DestinationID: entry, DestinationPosition: pending.Position}
			if err := f.database.ReorderAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, nextRow.ID, order); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("reordered across held head: %v", err)
			}
			if _, err := f.database.RetargetAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry, "", "", conns); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("retargeted while editing: %v", err)
			}
			expect(second, "renew", "expired")
			expect(second, "release", "released")
			if ok, err := f.database.ReleaseAgentLease(f.ctx, thread, "i.bob"); !ok || err != nil {
				t.Fatalf("release: %v", err)
			}
			next(0)
			if _, err := claim(""); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("claimed while editing: %v", err)
			}
			if _, err := save(AgentQueueEdit{}); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("unguarded edit: %v", err)
			}
			if _, err := save(second); !errors.Is(err, ErrAgentRequestStale) {
				t.Fatalf("competing edit: %v", err)
			}
			if err := f.database.WithdrawAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry, conns); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("withdraw: %v", err)
			}
			revision, want := pending.Revision, "alice-1"
			switch finish {
			case "save":
				updated, err := save(first)
				if err != nil || updated.Revision == revision {
					t.Fatalf("save: %v", err)
				}
				expect(first, "acquire", "changed")
				if _, err := claim(revision); !errors.Is(err, ErrAgentRequestStale) {
					t.Fatalf("stale claim: %v", err)
				}
				if _, err := f.database.ClaimAgentQueueEntry(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, entry, AgentClaim{ConnectionID: "i.alice", Body: pending.Body}, conns); !errors.Is(err, ErrAgentRequestStale) {
					t.Fatalf("legacy claim replaced the edited prompt: %v", err)
				}
				revision, want = updated.Revision, "updated"
			case "legacy":
				exec(t, f.database, `UPDATE space_agent_queue SET edit_hold_until=now()-interval '1 second' WHERE id=$1`, entry)
				updated, err := save(AgentQueueEdit{})
				if err != nil {
					t.Fatal(err)
				}
				revision, want = updated.Revision, "updated"
				if err := f.database.ReleaseExpiredQueueEdits(f.ctx); err != nil {
					t.Fatal(err)
				}
			case "release":
				expect(first, "release", "released")
				expect(first, "release", "released")
			case "expire":
				expire := func() {
					exec(t, f.database, `UPDATE space_agent_queue SET edit_hold_until=now()-interval '1 second' WHERE id=$1`, entry)
				}
				expire()
				expect(first, "renew", "expired")
				expect(second, "acquire", "held")
				expect(first, "release", "released")
				next(0)
				expire()
				for i := 0; i < 2; i++ {
					if err := f.database.ReleaseExpiredQueueEdits(f.ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := save(first); !errors.Is(err, ErrAgentRequestStale) {
				t.Fatalf("previous editor: %v", err)
			}
			next(1)
			sent, err := claim(revision)
			if err != nil || !sent.Lease || string(sent.Message.Body) != string(bodyFor(want)) {
				t.Fatalf("claim after %s: %v", finish, err)
			}
		})
	}
}

func TestQueueEditSimultaneousEditors(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID, "i.alice": f.alice.ID}
	thread := f.main.ID
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	pending := f.send(t, f.alice, thread, "alice-1", "i.alice", conns).Queued
	if pending == nil {
		t.Fatal("expected a queued turn")
	}
	type answer struct {
		edit   AgentQueueEdit
		status string
		err    error
	}
	answers := make(chan answer, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			edit := AgentQueueEdit{EditID: uuid.NewString(), ExpectedRevision: pending.Revision}
			<-start
			status, err := f.database.AgentQueueEditHold(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, pending.ID, "acquire", edit)
			answers <- answer{edit, status, err}
		}()
	}
	close(start)
	a, b := <-answers, <-answers
	if b.status == "held" {
		a, b = b, a
	}
	if a.status != "held" || b.status != "busy" || a.err != nil || b.err != nil {
		t.Fatalf("expected one winner and one blocked editor, got %s %v and %s %v", a.status, a.err, b.status, b.err)
	}
	save := func(edit AgentQueueEdit) error {
		_, err := f.database.EditAgentQueueEntryWithHold(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, thread, pending.ID, bodyFor("updated"), edit)
		return err
	}
	if err := save(b.edit); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("competing edit: %v", err)
	}
	if err := save(a.edit); err != nil {
		t.Fatalf("winning editor: %v", err)
	}
}
