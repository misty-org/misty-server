package db

import (
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestStartedAndFinishedTasksJoinTheCurrentCycle(t *testing.T) {
	f := newRolesFixture(t, "cycle-joins")
	home := f.home(t)
	weeks, weekday, off := 1, int(time.Now().UTC().Weekday()), false
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.owner.ID, f.space.ID, home.ID, SpaceTeamSetupInput{CycleWeeks: &weeks, CycleWeekday: &weekday}); err != nil {
		t.Fatal(err)
	}
	cycles := must(f.database.SpaceTeamCycles(f.ctx, f.crew.ID, f.space.ID, ""))
	current, next := cycles[2].ID, cycles[1].ID
	move := func(input SpaceTaskInput, status string) string {
		t.Helper()
		input.TeamID, input.Title = &home.ID, words("Paint")
		task := f.task(t, f.crew, input)
		return must(f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, task.ID, SpaceTaskInput{Status: &status})).CycleID
	}
	for status, want := range map[string]string{"in_progress": current, "in_review": current, "done": current, "backlog": "", "canceled": ""} {
		if got := move(SpaceTaskInput{}, status); got != want {
			t.Fatalf("a task that went to %s is in cycle %q, want %q", status, got, want)
		}
	}
	if got := move(SpaceTaskInput{CycleID: &next}, "in_progress"); got != next {
		t.Fatalf("a task left the cycle it was planned in for %q", got)
	}
	if task := f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Sand"), Status: words("in_progress")}); task.CycleID != current {
		t.Fatalf("a task made in progress is in cycle %q", task.CycleID)
	}
	setup, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.owner.ID, f.space.ID, home.ID, SpaceTeamSetupInput{CycleStarted: &off, CycleDone: &off})
	if err != nil || setup.CycleStarted || setup.CycleDone {
		t.Fatalf("UpdateSpaceTeamSetup() = %#v, %v", setup, err)
	}
	for _, status := range []string{"in_progress", "done"} {
		if got := move(SpaceTaskInput{}, status); got != "" {
			t.Fatalf("a task that went to %s joined cycle %q though the team turned that off", status, got)
		}
	}
}

func TestATaskCanNeedAPriorityToLeaveTriage(t *testing.T) {
	f := newRolesFixture(t, "triage-priority")
	home := f.home(t)
	on := true
	if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.owner.ID, f.space.ID, home.ID, SpaceTeamSetupInput{Triage: &on, TriagePriority: &on}); err != nil {
		t.Fatal(err)
	}
	waiting := func() string {
		return f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words("Ask"), Status: words("triage")}).ID
	}
	change := func(id string, input SpaceTaskInput) error {
		_, err := f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, id, input)
		return err
	}
	if err := change(waiting(), SpaceTaskInput{Status: words("todo")}); !errors.Is(err, ErrTaskNeedsPriority) {
		t.Fatalf("a task without a priority was accepted: %v", err)
	}
	if err := change(waiting(), SpaceTaskInput{Status: words("todo"), Priority: words("high")}); err != nil {
		t.Fatalf("a task given its priority as it was accepted: %v", err)
	}
	if err := change(waiting(), SpaceTaskInput{Status: words("canceled")}); err != nil {
		t.Fatalf("a task was declined: %v", err)
	}
}
