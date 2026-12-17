package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentItemTriageIsPrivateGuardedAndReversible(t *testing.T) {
	f := newAgentThreadFixture(t)
	id := f.main.ID
	index := func(reader string) *SpaceAgentThread {
		t.Helper()
		page, err := f.database.SpaceAgentThreads(f.ctx, reader, f.space.ID, "", 0)
		row := indexed(page, id)
		if err != nil || row == nil {
			t.Fatalf("read thread: %+v %v", row, err)
		}
		return row
	}
	update := func(reader string, p AgentThreadLifecyclePatch) error {
		_, err := f.database.SetAgentThreadLifecycle(f.ctx, reader, f.space.ID, f.channel.ID, id, p)
		return err
	}
	reader := f.alice.ID
	on, off := true, false
	now := time.Now().UTC()
	later := now.Add(time.Hour)
	initial := index(reader)
	seq := initial.LastSeq
	snooze := AgentThreadLifecyclePatch{ExpectedLastSeq: &seq, SnoozedUntil: &later}
	resolve := AgentThreadLifecyclePatch{ExpectedLastSeq: &seq, Settled: &on}
	if err := update(f.outsider(t).ID, resolve); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	for _, p := range []AgentThreadLifecyclePatch{
		{ExpectedLastSeq: &seq, Archived: &on},
		{ExpectedLastSeq: &seq, Settled: &on, SnoozedUntil: &later},
		{ExpectedLastSeq: &seq, SnoozedUntil: &now},
	} {
		if err := update(reader, p); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("invalid triage: %v", err)
		}
	}
	if err := update(reader, snooze); err != nil {
		t.Fatal(err)
	}
	if row := index(reader); row.SnoozedUntil == nil || row.SettledAt != nil {
		t.Fatalf("not snoozed: %+v", row)
	}
	if err := update(reader, resolve); err != nil {
		t.Fatal(err)
	}
	if row := index(reader); row.SnoozedUntil != nil || row.SettledAt == nil || row.LastSeq != initial.LastSeq || row.ReadSeq != initial.ReadSeq {
		t.Fatalf("unexpected change: %+v", row)
	}
	if other := index(f.bob.ID); other.SettledAt != nil || other.SnoozedUntil != nil {
		t.Fatalf("changed other reader: %+v", other)
	}
	if err := update(reader, AgentThreadLifecyclePatch{ExpectedLastSeq: &seq, Settled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PostAgentThreadComment(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, id, "comment", "new activity"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []AgentThreadLifecyclePatch{resolve, snooze} {
		if err := update(reader, p); !errors.Is(err, ErrAgentRequestStale) {
			t.Fatalf("stale change: %v", err)
		}
	}
	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	f.send(t, f.bob, id, "bob-1", "i.bob", conns)
	for _, state := range []string{AgentRunApproval, AgentRunInput} {
		if _, err := f.database.SetAgentRunState(f.ctx, f.bob.ID, "i.bob", id, state); err != nil {
			t.Fatal(err)
		}
		seq = index(reader).LastSeq
		for _, p := range []AgentThreadLifecyclePatch{resolve, snooze} {
			if err := update(reader, p); !errors.Is(err, ErrAgentThreadBusy) {
				t.Fatalf("live request: %v", err)
			}
		}
		if row := index(reader); row.SnoozedUntil != nil || row.SettledAt != nil || row.RunState == nil || *row.RunState != state || row.LastSeq != seq {
			t.Fatalf("request changed: %+v", row)
		}
	}
}
