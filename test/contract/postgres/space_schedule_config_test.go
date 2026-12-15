package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestSpaceScheduleReviewedConfig(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	host := testDevice(2)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	input := SpaceScheduleInput{ConversationID: channel, Target: host.ID, Name: "Review", Prompt: "Initial", Schedule: "@daily", Enabled: true}
	created, err := db.UpsertSpaceSchedule(ctx, user, space, input)
	if err != nil || created.ConfigVersion == "" {
		t.Fatalf("create returned %+v %v", created, err)
	}
	input.ID = created.ID
	input.IfVersion = created.ConfigVersion
	list := func() SpaceSchedule {
		t.Helper()
		rows, err := db.ListSpaceSchedules(ctx, user, space)
		if err != nil || len(rows) != 1 {
			t.Fatalf("list returned %+v %v", rows, err)
		}
		return rows[0]
	}
	if list().ConfigVersion != input.IfVersion {
		t.Fatal("list version differs from write result")
	}

	type result struct {
		row SpaceSchedule
		err error
	}
	results := make(chan result, 2)
	for _, prompt := range []string{"Phone review", "Desktop review"} {
		change := input
		change.Prompt = prompt
		go func() {
			saved, err := db.UpsertSpaceSchedule(ctx, user, space, change)
			results <- result{saved, err}
		}()
	}
	won, lost := <-results, <-results
	if won.err != nil {
		won, lost = lost, won
	}
	current := won.row.ConfigVersion
	if won.err != nil || !errors.Is(lost.err, ErrScheduleChanged) || current == "" || current == input.IfVersion || current != list().ConfigVersion {
		t.Fatalf("concurrent edits: %+v %+v", won, lost)
	}
	if id, err := db.RunSpaceScheduleNowIfCurrent(ctx, user, space, input.ID, input.IfVersion); !errors.Is(err, ErrScheduleChanged) || id != "" {
		t.Fatalf("stale run %q %v", id, err)
	}
	if err := db.DeleteSpaceScheduleIfCurrent(ctx, user, space, input.ID, input.IfVersion); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("stale delete %v", err)
	}
	if _, err := db.RunSpaceScheduleNowIfCurrent(ctx, f.alice.ID, space, input.ID, input.IfVersion); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("foreign stale run %v", err)
	}
	if s := list(); s.LastRunAt != nil || s.LastStatus != "" || s.ConfigVersion != current {
		t.Fatalf("unexpected stale side effects %+v", s)
	}
	if id, err := db.RunSpaceScheduleNowIfCurrent(ctx, user, space, input.ID, current); err != nil || id == "" {
		t.Fatalf("reviewed run %q %v", id, err)
	}
	if s := list(); s.LastRunAt == nil || s.LastStatus != "ok" || s.ConfigVersion != current {
		t.Fatalf("execution changed version %+v", s)
	}
	if err := db.DeleteSpaceScheduleIfCurrent(ctx, user, space, input.ID, current); err != nil {
		t.Fatalf("reviewed delete %v", err)
	}
}
