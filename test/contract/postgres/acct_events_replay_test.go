package db

import (
	db "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

func TestAcctReplayStopsAtItsLimitAndResumesFromItsCursor(t *testing.T) {
	f := newRolesFixture(t, "acct-replay-limit")
	cursor := f.lastEventID(t, f.crew.ID)
	made := []string{}
	for _, title := range []string{"First", "Second", "Third"} {
		message, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.owner.ID, f.space.ID, []db.MessageSpan{{Type: "text", Text: title}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, message.ID)
	}
	seen := []string{}
	for range made {
		replay, err := f.database.SpaceEventsReplay(f.ctx, f.crew.ID, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(replay.Events) != 1 {
			t.Fatalf("a replay of one from %d gave %d events", cursor, len(replay.Events))
		}
		cursor = replay.Events[0].ID
		seen = append(seen, replay.Events[0].EntityID)
	}
	if !sameStrings(seen, made) {
		t.Fatalf("paged replay saw %v, want the messages in order %v", seen, made)
	}
	if replay, err := f.database.SpaceEventsReplay(f.ctx, f.crew.ID, cursor, 1); err != nil || len(replay.Events) != 0 {
		t.Fatalf("replay past the last event = %#v, %v", replay.Events, err)
	}
	everything, err := f.database.SpaceEventsReplay(f.ctx, f.crew.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	all, err := f.database.SpaceEventsReplay(f.ctx, f.crew.ID, 0, 1000)
	if err != nil || len(everything.Events) != len(all.Events) {
		t.Fatalf("a replay with no limit gave %d events, want the default to hold all %d (%v)", len(everything.Events), len(all.Events), err)
	}
}
