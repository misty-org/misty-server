package db

import (
	"encoding/json"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestARunStartsWithItsPermit(t *testing.T) {
	f := newRolesFixture(t, "run-permit")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, allYes)
	run := f.run(t, f.crew, "run_permit", "")

	permit, err := f.database.RunPermit(f.ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if len(permit.Own) != len(agentrules.Pages()) {
		t.Fatalf("the owner's own pages = %d, want %d", len(permit.Own), len(agentrules.Pages()))
	}
	found := false
	for _, space := range permit.Spaces {
		for _, page := range space.Pages {
			if space.ID != f.space.ID || page.Page != agentrules.Tasks {
				continue
			}
			found = true
			var rules agentrules.Rules
			if err := json.Unmarshal(page.Rules, &rules); err != nil {
				t.Fatal(err)
			}
			if rules.Change["create"] != agentrules.Yes || page.Revision == 0 {
				t.Fatalf("the Space's Tasks permit = %+v", page)
			}
		}
	}
	if !found {
		t.Fatal("the Space's Tasks permit is missing")
	}
}

func TestWhatWasReadElsewhereComesAlong(t *testing.T) {
	f := newRolesFixture(t, "run-reads")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, allYes)
	run, own := f.runForOthers(t, f.crew, "run_reads"), f.run(t, f.crew, "run_own", "")
	create := RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID}
	if got := f.decided(t, run, create); got.Decision != agentrules.DecidedYes {
		t.Fatalf("before anything was read = %q (%s)", got.Decision, got.Reason)
	}
	for _, each := range []*OwnerRun{run, own} {
		if err := f.database.NoteRunReads(f.ctx, each, RunReads{Pages: map[string]bool{agentrules.MyWork: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.decided(t, own, create); got.Decision != agentrules.DecidedYes {
		t.Fatalf("after something private was read in the owner's own chat = %q (%s)", got.Decision, got.Reason)
	}
	if got := f.decided(t, run, create); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("after something private was read = %q (%s)", got.Decision, got.Reason)
	}
	if err := f.database.NoteRunReads(f.ctx, run, RunReads{Pages: map[string]bool{agentrules.Tasks: true}}); err == nil {
		t.Fatal("a Space's page was taken as the owner's own")
	}
}
