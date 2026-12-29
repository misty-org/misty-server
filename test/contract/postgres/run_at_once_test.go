package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentsAtOnceCannotGetPastTheHourlyLimitTogether(t *testing.T) {
	f := newRolesFixture(t, "at-once-limit")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, `{"change":{"create":"yes","edit":"yes","organize":"yes"},"changes_per_hour":10}`)
	runs := make([]*OwnerRun, 8)
	for n := range runs {
		runs[n] = f.run(t, f.crew, fmt.Sprint("run_at_once_", n), "")
		f.readRules(t, runs[n], f.space.ID, agentrules.Tasks)
	}
	tooMany := errors.New("over the limit")
	if allowed := atOnce(t, 40, tooMany, func(n int) error {
		decision, err := f.database.AllowRun(f.ctx, runs[n%len(runs)], RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID})
		if err == nil && decision.Decision == agentrules.DecidedLimit {
			return tooMany
		}
		return err
	}); allowed != 10 {
		t.Errorf("%d of 40 changes at once were allowed, not 10", allowed)
	}
}

func TestOnlyChangesToTheSamePageWaitForEachOther(t *testing.T) {
	f := newRolesFixture(t, "at-once-waits")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, allYes)
	f.setRules(t, f.space.ID, agentrules.Library, allYes)
	run := f.run(t, f.crew, "run_waits", "")
	f.readRules(t, run, f.space.ID, agentrules.Tasks, agentrules.Library)

	// Another agent of the same person is in the middle of changing a task.
	busy, err := f.database.Conn.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Rollback()
	if _, err := busy.Exec(`SELECT pg_advisory_xact_lock(hashtext($1))`, "run-changes:"+f.crew.ID+":"+f.space.ID+":"+agentrules.Tasks); err != nil {
		t.Fatal(err)
	}
	soon := func(tool string, check bool) error {
		ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
		defer cancel()
		ask := f.database.AllowRun
		if check {
			ask = f.database.CheckRun
		}
		_, err := ask(ctx, run, RunRequest{Tool: tool, SpaceID: f.space.ID})
		return err
	}
	if err := soon("teams.task_list", false); err != nil {
		t.Errorf("reading tasks: %v", err)
	}
	if err := soon("teams.task_create", true); err != nil {
		t.Errorf("asking whether a task may be made: %v", err)
	}
	if err := soon("library.save", false); err != nil {
		t.Errorf("making a page: %v", err)
	}
	if err := soon("teams.task_create", false); err == nil || errors.Is(err, ErrOwnerSyncInvalid) {
		t.Errorf("making another task didn't wait: %v", err)
	}
}

// Calls of one family that read the same places in another order each note all of them.
func TestReadingTheSamePlacesAtOnceNeverGetsStuck(t *testing.T) {
	f := newRolesFixture(t, "at-once-places")
	f.confirmDevice(t, f.crew, memoryDevice)
	run := f.run(t, f.crew, "run_places", "")
	f.readRules(t, run, f.space.ID, agentrules.Social)
	channels := make([]string, 12)
	for n := range channels {
		channel, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, fmt.Sprint("room-", n), nil)
		if err != nil {
			t.Fatal(err)
		}
		channels[n] = channel.ID
	}
	atOnce(t, 60, nil, func(n int) error {
		turned := slices.Concat(channels[n%len(channels):], channels[:n%len(channels)])
		_, err := f.database.AllowRun(f.ctx, run, RunRequest{Tool: "spaces.messages_read", SpaceID: f.space.ID, Places: map[string][]string{"channel": turned}})
		return err
	})
	if n := f.count(t, `SELECT count(*) FROM owner_run_sources WHERE root_run_id=$1 AND place LIKE 'channel:%'`, run.ID); n != len(channels) {
		t.Errorf("%d places were noted, not %d", n, len(channels))
	}
}
