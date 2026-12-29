package db

import (
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

// What an agent writes where only its owner can open it needs no yes for having read the owner's own things. What it
// brings from another Space, and what everyone there can open, still does.
func TestAPrivatePageAsksOnlyForAnotherSpacesWords(t *testing.T) {
	a := newArtifactsFixture(t, "run-kept")
	f := a.rolesFixture
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	for _, id := range []string{f.space.ID, other.ID} {
		f.setRules(t, id, agentrules.Library, allYes)
		f.setRules(t, id, agentrules.Tasks, allYes)
	}
	shared, private := a.create(t, f.crew.ID, "Plan", "Fly"), a.input(t, f.crew.ID, "Diary", "Mine")
	no := false
	private.Shared = &no
	written, err := f.database.CreateArtifact(f.ctx, private)
	if err != nil {
		t.Fatal(err)
	}
	write := func(pageID string, change func(*RunRequest)) RunRequest {
		req := RunRequest{Tool: "notebook.write", SpaceID: f.space.ID, Places: map[string][]string{"page": {pageID}}}
		if change != nil {
			change(&req)
		}
		return req
	}

	run := f.run(t, f.crew, "run_kept", "")
	f.readRules(t, run, f.space.ID, agentrules.Library, agentrules.Tasks)
	f.readRules(t, run, other.ID, agentrules.Tasks)
	f.readRules(t, run, "", agentrules.Calendar)
	f.asRun(t, run, RunRequest{Tool: "calendar.read"})
	if got := f.decided(t, run, write(written.Artifact.ID, nil)); got.Decision != agentrules.DecidedYes || !got.Kept {
		t.Fatalf("the owner's private page = %q (%s), kept %v", got.Decision, got.Reason, got.Kept)
	}
	if got := f.decided(t, run, write(shared.ID, nil)); got.Decision != agentrules.DecidedAsk || got.Kept {
		t.Fatalf("a page everyone can open = %q (%s), kept %v", got.Decision, got.Reason, got.Kept)
	}
	both := write(shared.ID, func(req *RunRequest) {
		req.Places["page"] = []string{written.Artifact.ID, shared.ID}
	})
	if got := f.decided(t, run, both); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("a private and a shared page at once = %q (%s)", got.Decision, got.Reason)
	}
	creates := RunRequest{Tool: "library.save", SpaceID: f.space.ID}
	if got := f.decided(t, run, creates); got.Decision != agentrules.DecidedYes || !got.Kept {
		t.Fatalf("a new private file = %q (%s), kept %v", got.Decision, got.Reason, got.Kept)
	}
	creates.Shares = true
	if got := f.decided(t, run, creates); got.Decision != agentrules.DecidedAsk || got.Kept {
		t.Fatalf("a new file for everyone = %q (%s), kept %v", got.Decision, got.Reason, got.Kept)
	}

	if _, err := f.database.SpaceTasks(f.asRun(t, run, RunRequest{Tool: "teams.task_list", SpaceID: other.ID}), f.crew.ID, other.ID, SpaceTaskQuery{}); err != nil {
		t.Fatal(err)
	}
	if got := f.decided(t, run, write(written.Artifact.ID, nil)); got.Decision != agentrules.DecidedAsk ||
		!slices.ContainsFunc(got.From, func(from agentrules.Source) bool { return from.SpaceID == other.ID }) {
		t.Fatalf("another Space's words in a private page = %q (%s) from %+v", got.Decision, got.Reason, got.From)
	}
}

func TestABriefForASpaceLeavesOutWhatOnlyItsOwnerKnows(t *testing.T) {
	f := newRolesFixture(t, "memory-brief")
	f.confirmDevice(t, f.crew, memoryDevice)
	open, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, "launch", nil)
	if err != nil {
		t.Fatal(err)
	}
	said := f.say(t, f.crew, open.ID, "Acme launches on 12 January")
	f.refresh(t, f.crew)
	f.learn(t, f.crew, f.space.ID, "Acme launches on 12 January", MemorySource{Kind: "channel", PlaceID: open.ID, ItemID: said.ID}, "")
	f.chat(t, f.crew, "sess_plain", "", "Acme needs a second engineer", "Noted.")
	f.learn(t, f.crew, "", "Acme needs a second engineer", MemorySource{Kind: "chat", PlaceID: "sess_plain", ItemID: "sess_plain_1"}, "")

	brief := func(sharedOnly bool) (*MemoryBrief, []string) {
		t.Helper()
		found, err := f.database.MemoryBrief(f.ctx, f.crew.ID, nil, "sess_new", "What does Acme need for the launch?", sharedOnly)
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{}
		for _, hit := range slices.Concat(found.AboutYou, found.Fitting, found.Recent, found.HowTos) {
			lines = append(lines, hit.Line)
		}
		return found, lines
	}
	whole, lines := brief(false)
	if !teaches(lines, "12 January") || !teaches(lines, "second engineer") || !whole.Private || whole.SharedOnly {
		t.Fatalf("the owner's own brief = %+v", whole)
	}
	shared, lines := brief(true)
	if !teaches(lines, "12 January") || teaches(lines, "second engineer") || shared.Private || !shared.SharedOnly {
		t.Fatalf("a brief for a Space = %+v", shared)
	}
	if len(shared.Spaces) != 1 || shared.Spaces[0].ID != f.space.ID {
		t.Fatalf("where the brief came from = %+v", shared.Spaces)
	}
}

func TestABotsCalendarChangeSaysHowToUndoIt(t *testing.T) {
	f := newRolesFixture(t, "calendar-undo")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_plans")
	start := time.Now().Add(24 * time.Hour).Truncate(time.Minute)
	end := start.Add(time.Hour)
	made, err := f.database.CreateCalendarEvent(f.ctx, f.crew.ID, CreateCalendarEventInput{
		Kind: "work_session", Title: "Write the report", StartAt: &start, EndAt: &end, ActorKind: "bot", ActorBotID: "bot_plans"})
	if err != nil || made.ChangeID == "" {
		t.Fatalf("a Bot's event = %+v, %v", made, err)
	}
	undone, err := f.database.UndoCalendarChange(f.ctx, f.crew.ID, made.ChangeID)
	if err != nil || !slices.Contains(undone.Reverted, made.Event.ID) {
		t.Fatalf("undo = %+v, %v", undone, err)
	}
	if found, err := f.database.ListCalendarRange(f.ctx, f.crew.ID, start.Add(-time.Hour), end); err != nil || len(found.Events) != 0 {
		t.Fatalf("the calendar after undo = %+v, %v", found, err)
	}
}
