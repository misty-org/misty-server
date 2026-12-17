package db

import (
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

// Disabled schedules with synthetic failed attempts, no machine or agent.
func TestSpaceScheduleHistoryPaging(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	create := func(name string) SpaceSchedule {
		t.Helper()
		schedule, err := db.UpsertSpaceSchedule(ctx, user, space, SpaceScheduleInput{ConversationID: channel, Name: name, Prompt: "Draft", Schedule: "@daily", Enabled: false})
		if err != nil {
			t.Fatal(err)
		}
		return schedule
	}
	task, other := create("Main"), create("Other")
	seed := func(task SpaceSchedule, total int, stamp string) {
		t.Helper()
		_, err := db.Conn.ExecContext(ctx, `INSERT INTO space_schedule_attempts(id,schedule_id,channel_id,automatic,queued,attempted_at)
   SELECT $1::text||'_'||lpad(n::text,3,'0'),$1,$2,true,false,$4::timestamptz
   FROM generate_series(1,$3::int) AS n`, task.ID, channel, total, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	seed(task, 104, "2026-12-01T00:00:00.000123Z")
	seed(other, 1, "2026-12-01T00:00:00.000123Z")
	load := func(before, attempt string) ScheduleHistoryPage {
		t.Helper()
		page, err := db.SpaceScheduleHistoryPage(ctx, user, space, task.ID, task.ConfigVersion, before, attempt)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	legacy, err := db.SpaceScheduleHistory(ctx, user, space, task.ID, "")
	if err != nil || len(legacy) != 50 {
		t.Fatalf("legacy %v %d", err, len(legacy))
	}
	first := load("", "")
	if len(first.Runs) != 100 || first.Before != task.ID+"_005" {
		t.Fatalf("first page %d %q", len(first.Runs), first.Before)
	}
	if _, err = db.Conn.ExecContext(ctx, `INSERT INTO space_schedule_attempts(id,schedule_id,channel_id,automatic,queued,attempted_at) VALUES($1::text||'_new',$1,$2,false,false,'2026-12-02T00:00:00Z')`, task.ID, channel); err != nil {
		t.Fatal(err)
	}
	last := load(first.Before, "")
	if len(last.Runs) != 4 || last.Before != "" || last.Runs[0].ID != task.ID+"_004" {
		t.Fatalf("second page %+v", last)
	}
	if got := load("", task.ID+"_001"); len(got.Runs) != 1 || got.Runs[0] != last.Runs[3] {
		t.Fatalf("exact lookup %+v", got)
	}
	foreign := other.ID + "_001"
	if len(load(foreign, "").Runs) != 0 || len(load("", foreign).Runs) != 0 {
		t.Fatal("used a foreign selector")
	}
	if _, err = db.SpaceScheduleHistoryPage(ctx, f.alice.ID, space, task.ID, task.ConfigVersion, first.Before, ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("owner %v", err)
	}
	if _, err = db.SpaceScheduleHistoryPage(ctx, user, space, task.ID, "stale", "", task.ID+"_001"); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("revision %v", err)
	}
}
