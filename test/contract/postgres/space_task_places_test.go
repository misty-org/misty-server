package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

// A team finishes thousands of tasks over the years, and drags others to the top every day.
func TestATeamNeverRunsOutOfPlacesForItsTasks(t *testing.T) {
	f := newRolesFixture(t, "task-places")
	team, err := f.makeTeam(t, f.crew, teamNamed("Website"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) *SpaceTask {
		t.Helper()
		task, err := f.database.CreateSpaceTask(f.ctx, f.crew.ID, f.space.ID, SpaceTaskInput{TeamID: &team.ID, Title: words(title)})
		if err != nil {
			t.Fatalf("%s: %v", title, err)
		}
		return task
	}
	change := func(task *SpaceTask, input SpaceTaskInput) *SpaceTask {
		t.Helper()
		out, err := f.database.UpdateSpaceTask(f.ctx, f.crew.ID, f.space.ID, task.ID, input)
		if err != nil {
			t.Fatalf("%s: %v", task.Title, err)
		}
		return out
	}
	for n := range 500 {
		change(add(fmt.Sprint("Done ", n)), SpaceTaskInput{Status: words("done")})
	}

	titles := func() string {
		t.Helper()
		open, err := f.database.SpaceTasks(f.ctx, f.crew.ID, f.space.ID, SpaceTaskQuery{TeamID: team.ID})
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, task := range open.Tasks {
			out = append(out, task.Title)
		}
		return strings.Join(out, " ")
	}
	a, b, c := add("A"), add("B"), add("C")
	top := ""
	for range 200 {
		c = change(c, SpaceTaskInput{After: &top})
		b = change(b, SpaceTaskInput{After: &top})
	}
	if got := titles(); got != "B C A" {
		t.Errorf("after many moves to the top = %q", got)
	}
	// The same two change places below the first one, which leaves less room each time.
	for range 200 {
		a = change(a, SpaceTaskInput{After: &b.ID})
		c = change(c, SpaceTaskInput{After: &b.ID})
	}
	if got := titles(); got != "B C A" {
		t.Errorf("after many moves between two = %q", got)
	}

	// A list that was filled up before still takes another task, and keeps its order.
	for n, task := range []*SpaceTask{b, c, a} {
		f.exec(t, `UPDATE space_tasks SET rank=$2 WHERE id=$1`, task.ID, strings.Repeat("z", 62)+fmt.Sprintf("z%c", 'x'+n))
	}
	before := f.count(t, `SELECT count(*) FROM space_events WHERE space_id=$1 AND event_type='task.reordered'`, f.space.ID)
	add("D")
	if got := titles(); got != "B C A D" {
		t.Errorf("after a full list got another task = %q", got)
	}
	if n := f.count(t, `SELECT count(*) FROM space_events WHERE space_id=$1 AND event_type='task.reordered'`, f.space.ID); n != before+1 {
		t.Errorf("the apps heard %d times that the list was spread out, not once", n-before)
	}
}

func TestAListAskedOfOneTeamIsOnlyThatTeams(t *testing.T) {
	f := newRolesFixture(t, "one-team-lists")
	loud, err := f.makeTeam(t, f.crew, teamNamed("Loud"))
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := f.makeTeam(t, f.crew, teamNamed("Quiet"))
	if err != nil {
		t.Fatal(err)
	}
	weeks := 1
	for _, team := range []string{loud.ID, quiet.ID} {
		if _, err := f.database.UpdateSpaceTeamSetup(f.ctx, f.crew.ID, f.space.ID, team, SpaceTeamSetupInput{CycleWeeks: &weeks}); err != nil {
			t.Fatal(err)
		}
	}
	f.task(t, f.crew, SpaceTaskInput{TeamID: &quiet.ID, Title: words("Paint the rocket")})
	for n := range 30 {
		f.task(t, f.crew, SpaceTaskInput{TeamID: &loud.ID, Title: words(fmt.Sprint("Rocket ", n))})
	}

	hits, err := f.database.SearchSpaceTasks(f.ctx, f.crew.ID, f.space.ID, quiet.ID, "rocket")
	if err != nil || len(hits) != 1 || hits[0].Task.Title != "Paint the rocket" {
		t.Fatalf("SearchSpaceTasks() = %#v, %v", hits, err)
	}
	cycles, err := f.database.SpaceTeamCycles(f.ctx, f.crew.ID, f.space.ID, quiet.ID)
	if err != nil || len(cycles) == 0 {
		t.Fatalf("SpaceTeamCycles() = %#v, %v", cycles, err)
	}
	for _, cycle := range cycles {
		if cycle.TeamID != quiet.ID {
			t.Fatalf("a cycle of team %s came with those of %s", cycle.TeamID, quiet.ID)
		}
	}
	private := true
	if _, err := f.database.UpdateSpaceTeam(f.ctx, f.crew.ID, f.space.ID, quiet.ID, SpaceTeamInput{Private: &private}); err != nil {
		t.Fatal(err)
	}
	for _, team := range []string{quiet.ID, "team_nowhere"} {
		if _, err := f.database.SearchSpaceTasks(f.ctx, f.rest.ID, f.space.ID, team, "rocket"); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("a search in team %s said %v", team, err)
		}
		if _, err := f.database.SpaceTeamCycles(f.ctx, f.rest.ID, f.space.ID, team); !errors.Is(err, ErrSpaceNotFound) {
			t.Fatalf("the cycles of team %s said %v", team, err)
		}
	}
}

func TestTasksClosedTogetherAllComeInTheirPages(t *testing.T) {
	f := newRolesFixture(t, "closed-pages")
	home := f.home(t)
	for n := range 7 {
		f.task(t, f.crew, SpaceTaskInput{TeamID: &home.ID, Title: words(fmt.Sprint("Done ", n)), Status: words("done")})
	}
	f.exec(t, `UPDATE space_tasks SET completed_at=now() WHERE space_id=$1`, f.space.ID)
	seen := map[string]bool{}
	for query := (SpaceTaskQuery{Closed: true, Limit: 2}); ; {
		page, err := f.database.SpaceTasks(f.ctx, f.crew.ID, f.space.ID, query)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range page.Tasks {
			seen[task.ID] = true
		}
		if page.Next == "" {
			break
		}
		query.Before = page.Next
	}
	if len(seen) != 7 {
		t.Fatalf("%d of 7 tasks closed together came", len(seen))
	}
}
