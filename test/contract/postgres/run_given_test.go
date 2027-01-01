package db

import (
	"errors"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// passOf starts a run with what it is given, and answers a look at it as its next request finds it.
func (f rolesFixture) passOf(t *testing.T, in StartRunInput) func() *OwnerRun {
	t.Helper()
	in.Kind, in.DeviceID = "agent", memoryDevice
	if in.BotID != "" {
		in.Kind = "bot"
	}
	started, err := f.database.StartRun(f.ctx, f.crew.ID, in)
	if err != nil {
		t.Fatalf("StartRun(%s) = %v", in.ID, err)
	}
	return func() *OwnerRun {
		t.Helper()
		run, err := f.database.VerifyRunPass(f.ctx, started.Pass.Token)
		if err != nil {
			t.Fatalf("the pass of %s = %v", in.ID, err)
		}
		return run
	}
}

func (f rolesFixture) says(t *testing.T, run *OwnerRun, tool, spaceID string) string {
	t.Helper()
	got, err := f.database.CheckRun(f.ctx, run, RunRequest{Tool: tool, SpaceID: spaceID})
	if errors.Is(err, ErrSpaceForbidden) {
		return agentrules.DecidedNo
	}
	if err != nil {
		t.Fatalf("%s by %s = %v", tool, run.ID, err)
	}
	return got.Decision
}

func TestAHelperGetsNoMoreThanItsParent(t *testing.T) {
	f := newRolesFixture(t, "given-helper")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	for _, space := range []string{f.space.ID, other.ID} {
		f.setRules(t, space, agentrules.Tasks, allYes)
	}
	parent := testkit.GivenIn([]string{f.space.ID})
	parent.Mode, parent.Minutes, parent.Engine = permit.Asks, 5, "claude"
	parent.Rules.Groups = map[permit.Group]permit.Answer{permit.Change: permit.No}
	f.passOf(t, StartRunInput{ID: "run_parent", Given: parent})

	everything := permit.Open()
	everything.Engine, everything.Minutes = "codex", 500
	helper := f.passOf(t, StartRunInput{ID: "run_helper", ParentRunID: "run_parent", Given: everything})()
	given := helper.Given
	if given.Mode != permit.Asks || given.Minutes != 5 || given.Engine != "codex" || given.Rules.Groups[permit.Change] != permit.No ||
		given.Reach[permit.Space].Any || !slices.Equal(helper.SpaceIDs, []string{f.space.ID}) {
		t.Fatalf("the helper was given %+v", given)
	}
	for tool, want := range map[string]string{"teams.task_create": agentrules.DecidedNo, "teams.task_list": agentrules.DecidedYes} {
		if got := f.says(t, helper, tool, f.space.ID); got != want {
			t.Errorf("%s = %q, want %q", tool, got, want)
		}
	}
	if got := f.says(t, helper, "teams.task_list", other.ID); got != agentrules.DecidedNo {
		t.Errorf("another Space = %q", got)
	}

	// A helper may be held to less, and its own limit counts beside the family's.
	less := permit.Open()
	less.Minutes = 1
	f.passOf(t, StartRunInput{ID: "run_short", ParentRunID: "run_parent", Given: less})
	used := 60
	if run, err := f.database.UpdateRun(f.ctx, f.crew.ID, "run_short", memoryDevice, RunPatch{SecondsUsed: &used}); err != nil || !run.OverLimit {
		t.Errorf("a helper that used up its minute = %+v, %v", run, err)
	}
	if run, err := f.database.UpdateRun(f.ctx, f.crew.ID, "run_helper", memoryDevice, RunPatch{}); err != nil || run.OverLimit {
		t.Errorf("the one beside it = %+v, %v", run, err)
	}
}

func TestNarrowingCountsAtOnce(t *testing.T) {
	f := newRolesFixture(t, "given-narrowed")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	for _, space := range []string{f.space.ID, other.ID} {
		f.setRules(t, space, agentrules.Tasks, allYes)
	}
	parent := f.passOf(t, StartRunInput{ID: "run_parent", Given: permit.Open()})
	helper := f.passOf(t, StartRunInput{ID: "run_helper", ParentRunID: "run_parent", Given: permit.Open()})
	beside := f.passOf(t, StartRunInput{ID: "run_beside", Given: permit.Open()})
	check := func(when string, run func() *OwnerRun, tool, spaceID, want string) {
		t.Helper()
		if got := f.says(t, run(), tool, spaceID); got != want {
			t.Errorf("%s, %s by %s = %q, want %q", when, tool, run().ID, got, want)
		}
	}
	for _, run := range []func() *OwnerRun{parent, helper} {
		check("before", run, "teams.task_create", other.ID, agentrules.DecidedYes)
	}

	less := testkit.GivenIn([]string{f.space.ID})
	if _, err := f.database.NarrowRun(f.ctx, f.crew.ID, "run_parent", less); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() *OwnerRun{parent, helper} {
		check("in one Space", run, "teams.task_create", other.ID, agentrules.DecidedNo)
		check("in one Space", run, "teams.task_create", f.space.ID, agentrules.DecidedYes)
	}
	plan := permit.Open()
	plan.Mode = permit.Plan
	if _, err := f.database.NarrowRun(f.ctx, f.crew.ID, "run_parent", plan); err != nil {
		t.Fatal(err)
	}
	// Asking for everything again gives nothing back.
	if _, err := f.database.NarrowRun(f.ctx, f.crew.ID, "run_parent", permit.Open()); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() *OwnerRun{parent, helper} {
		check("planning", run, "teams.task_create", f.space.ID, agentrules.DecidedNo)
		check("planning", run, "teams.task_list", f.space.ID, agentrules.DecidedYes)
		check("planning", run, "teams.task_list", other.ID, agentrules.DecidedNo)
		answer, err := f.database.RunPermit(f.ctx, run())
		if err != nil || answer.Given.Mode != permit.Plan || !slices.Equal(answer.Given.Reach[permit.Space].These, []string{f.space.ID}) {
			t.Errorf("what its computer reads = %+v, %v", answer, err)
		}
	}
	check("beside it", beside, "teams.task_create", other.ID, agentrules.DecidedYes)

	// Somebody else's run isn't there.
	for _, who := range []string{f.rest.ID, f.owner.ID} {
		if _, err := f.database.NarrowRun(f.ctx, who, "run_beside", plan); !errors.Is(err, ErrOwnerSyncNotFound) {
			t.Errorf("narrowing another person's run = %v", err)
		}
	}
	f.confirmDevice(t, f.rest, memoryDevice)
	if _, err := f.database.StartRun(f.ctx, f.rest.ID, StartRunInput{ID: "run_under", Kind: "agent", ParentRunID: "run_beside", DeviceID: memoryDevice, Given: permit.Open()}); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Errorf("a helper under another person's run = %v", err)
	}
	if _, err := f.database.NarrowRun(f.ctx, f.crew.ID, "run_beside", permit.Given{}); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Errorf("narrowing to nothing that can be read = %v", err)
	}
	check("afterwards", beside, "teams.task_create", other.ID, agentrules.DecidedYes)
}

func TestTakingAComputerAwayEndsItsRuns(t *testing.T) {
	f := newRolesFixture(t, "given-device")
	f.confirmDevice(t, f.crew, memoryDevice)
	started, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_1", Kind: "agent", DeviceID: memoryDevice, Given: permit.Open()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.VerifyRunPass(f.ctx, started.Pass.Token); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE account_devices SET revoked_at=now() WHERE user_id=$1 AND device_id=$2`, f.crew.ID, memoryDevice)
	if run, err := f.database.VerifyRunPass(f.ctx, started.Pass.Token); err == nil {
		t.Fatalf("the pass still opens %+v", run)
	}
}

func TestACardCountsAsItIsNow(t *testing.T) {
	f := newRolesFixture(t, "given-card")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	for _, space := range []string{f.space.ID, other.ID} {
		f.setRules(t, space, agentrules.Tasks, allYes)
	}
	f.bot(t, f.crew, "bot_card")
	f.botJob(t, f.crew, "bot_card", "job_card", nil)
	job := f.passOf(t, StartRunInput{ID: "job_card", BotID: "bot_card", Given: permit.Open()})
	helper := f.passOf(t, StartRunInput{ID: "run_helper", ParentRunID: "job_card", Given: permit.Open()})
	for _, step := range []struct{ card, here, there string }{
		{`{"allowed_spaces":["*"]}`, agentrules.DecidedYes, agentrules.DecidedYes},
		{`{"allowed_spaces":[]}`, agentrules.DecidedYes, agentrules.DecidedYes},
		{`{"allowed_spaces":["` + f.space.ID + `"]}`, agentrules.DecidedYes, agentrules.DecidedNo},
		{`{}`, agentrules.DecidedNo, agentrules.DecidedNo},
		{`{"allowed_spaces":"all"}`, agentrules.DecidedNo, agentrules.DecidedNo},
	} {
		f.exec(t, `UPDATE owner_bots SET card_json=$2 WHERE id=$1`, "bot_card", step.card)
		for _, run := range []func() *OwnerRun{job, helper} {
			here, there := f.says(t, run(), "teams.task_create", f.space.ID), f.says(t, run(), "teams.task_create", other.ID)
			if here != step.here || there != step.there {
				t.Errorf("%s with the card %s = %q and %q, want %q and %q", run().ID, step.card, here, there, step.here, step.there)
			}
		}
	}
}

func TestARunWithoutWhatItIsGivenMayDoNothing(t *testing.T) {
	f := newRolesFixture(t, "given-damaged")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, allYes)
	unknown := permit.Open()
	unknown.Mode = "anything"
	for name, given := range map[string]permit.Given{"none": {}, "an unknown mode": unknown} {
		if _, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_no", Kind: "agent", DeviceID: memoryDevice, Given: given}); !errors.Is(err, ErrOwnerSyncInvalid) {
			t.Errorf("starting with %s = %v", name, err)
		}
	}
	parent := f.passOf(t, StartRunInput{ID: "run_parent", Given: permit.Open()})
	helper := f.passOf(t, StartRunInput{ID: "run_helper", ParentRunID: "run_parent", Given: permit.Open()})
	for _, damaged := range []string{`{}`, `{"mode":"full","rules":{},"reach":{"space":{"any":true}},"more":1}`} {
		f.exec(t, `UPDATE owner_runs SET given=$2 WHERE id=$1`, "run_parent", damaged)
		for _, run := range []func() *OwnerRun{parent, helper} {
			for _, tool := range []string{"teams.task_list", "teams.task_create"} {
				if got := f.says(t, run(), tool, f.space.ID); got != agentrules.DecidedNo {
					t.Errorf("%s by %s with %s above = %q", tool, run().ID, damaged, got)
				}
			}
		}
	}
}
