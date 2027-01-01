package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// botJob puts a Bot to work without registering a run for it.
func (f rolesFixture) botJob(t *testing.T, of *User, botID, id string, change func(*CreateBotJobInput)) {
	t.Helper()
	in := CreateBotJobInput{ID: id, BotID: botID, SessionID: "talk_" + id, DeviceID: memoryDevice, Title: "Work"}
	if change != nil {
		change(&in)
	}
	if _, err := f.database.CreateBotJob(f.ctx, of.ID, in); err != nil {
		t.Fatalf("CreateBotJob(%s) = %v", id, err)
	}
}

func (f rolesFixture) startBot(of *User, botID, id string, change func(*StartRunInput)) (*OwnerRun, error) {
	in := StartRunInput{ID: id, Kind: "bot", BotID: botID, SessionID: "talk_" + id, DeviceID: memoryDevice, Given: permit.Open()}
	if change != nil {
		change(&in)
	}
	started, err := f.database.StartRun(f.ctx, of.ID, in)
	if err != nil {
		return nil, err
	}
	return started.Run, nil
}

func (f rolesFixture) botRun(t *testing.T, of *User, botID, id string, change func(*StartRunInput)) *OwnerRun {
	t.Helper()
	run, err := f.startBot(of, botID, id, change)
	if err != nil {
		t.Fatalf("StartRun(%s) = %v", id, err)
	}
	return run
}

func (f rolesFixture) runNow(t *testing.T, of *User, id string) *OwnerRun {
	t.Helper()
	run, err := f.database.OwnerRun(f.ctx, of.ID, id)
	if err != nil {
		t.Fatalf("OwnerRun(%s) = %v", id, err)
	}
	return run
}

func (f rolesFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.database.Conn.Exec(query, args...); err != nil {
		t.Fatalf("%s = %v", query, err)
	}
}

func (f rolesFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.database.Conn.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("%s = %v", query, err)
	}
	return count
}

func TestNoSpacesIsNotEverySpace(t *testing.T) {
	f := newRolesFixture(t, "run-spaces")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	start := func(id, parentID string, spaceIDs []string) *OwnerRun {
		t.Helper()
		started, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: id, Kind: "agent", ParentRunID: parentID, DeviceID: memoryDevice, Given: testkit.GivenIn(spaceIDs)})
		if err != nil {
			t.Fatalf("StartRun(%s) = %v", id, err)
		}
		if again := f.runNow(t, f.crew, id); (again.SpaceIDs == nil) != (started.Run.SpaceIDs == nil) || !slices.Equal(again.SpaceIDs, started.Run.SpaceIDs) {
			t.Fatalf("%s forgot its Spaces: %#v, then %#v", id, started.Run.SpaceIDs, again.SpaceIDs)
		}
		return started.Run
	}
	if run := start("run_all", "", nil); run.SpaceIDs != nil || !run.AllowsSpace(f.space.ID) {
		t.Errorf("no list = %#v, want every Space", run.SpaceIDs)
	}
	if run := start("run_none", "", []string{}); run.SpaceIDs == nil || run.AllowsSpace(f.space.ID) {
		t.Errorf("an empty list = %#v, want no Space", run.SpaceIDs)
	}
	start("run_one", "", []string{f.space.ID})
	if run := start("run_one_child", "run_one", []string{other.ID}); run.SpaceIDs == nil || len(run.SpaceIDs) != 0 {
		t.Errorf("a child that asks for a Space its parent hasn't = %#v, want none", run.SpaceIDs)
	}
	if run := start("run_one_all", "run_one", nil); !slices.Equal(run.SpaceIDs, []string{f.space.ID}) {
		t.Errorf("a child that asks for all = %#v, want its parent's", run.SpaceIDs)
	}
	if run := start("run_none_child", "run_none", nil); run.SpaceIDs == nil || len(run.SpaceIDs) != 0 {
		t.Errorf("the child of one without Spaces = %#v, want none", run.SpaceIDs)
	}

	f.bot(t, f.crew, "bot_spaces")
	issue := func(jobID string, spaceIDs []string) *OwnerRun {
		t.Helper()
		f.botJob(t, f.crew, "bot_spaces", jobID, nil)
		issued, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: jobID, Kind: "bot", BotID: "bot_spaces", DeviceID: memoryDevice, Given: testkit.GivenIn(spaceIDs)})
		if err != nil {
			t.Fatal(err)
		}
		run, err := f.database.VerifyRunPass(f.ctx, issued.Pass.Token)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	if run := issue("job_all", nil); run.SpaceIDs != nil {
		t.Errorf("a Bot without a list = %#v, want every Space", run.SpaceIDs)
	}
	if run := issue("job_none", []string{}); run.SpaceIDs == nil || len(run.SpaceIDs) != 0 {
		t.Errorf("a Bot with an empty list = %#v, want none", run.SpaceIDs)
	}
}

func TestALaterRunGoesOnWithTheJob(t *testing.T) {
	f := newRolesFixture(t, "run-goes-on")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	start := func(in StartRunInput) (*OwnerRun, error) {
		in.Kind, in.DeviceID = "agent", memoryDevice
		started, err := f.database.StartRun(f.ctx, f.crew.ID, in)
		if err != nil {
			return nil, err
		}
		return started.Run, nil
	}
	limited := permit.Open()
	limited.Minutes, limited.Cents = 10, 100
	if _, err := start(StartRunInput{ID: "run_top", Given: limited}); err != nil {
		t.Fatal(err)
	}
	child, err := start(StartRunInput{ID: "run_child", ParentRunID: "run_top", Given: testkit.GivenIn([]string{f.space.ID})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateRun(f.ctx, f.crew.ID, child.ID, memoryDevice, RunPatch{State: "done"}); err != nil {
		t.Fatal(err)
	}
	more := testkit.GivenIn([]string{f.space.ID, other.ID})
	more.Minutes = 999
	next, err := start(StartRunInput{ID: "run_child_2", ContinuesRunID: "run_child", Given: more})
	if err != nil {
		t.Fatal(err)
	}
	if next.RootRunID != "run_top" || next.ParentRunID != "run_top" || next.Depth != child.Depth || next.Given.Minutes != 10 || next.Given.Cents != 100 ||
		!slices.Equal(next.SpaceIDs, []string{f.space.ID}) {
		t.Fatalf("the later run = %+v", next)
	}
	if again, err := start(StartRunInput{ID: "run_child_3", ContinuesRunID: "run_child_2", Given: permit.Open()}); err != nil || !slices.Equal(again.SpaceIDs, []string{f.space.ID}) {
		t.Fatalf("the one after that = %+v, %v", again, err)
	}
	// What belongs to another person, another kind of agent or nobody can't be gone on with.
	if _, err := start(StartRunInput{ID: "run_lost", ContinuesRunID: "run_nowhere", Given: permit.Open()}); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("going on with an unknown run = %v", err)
	}
	f.confirmDevice(t, f.rest, memoryDevice)
	if _, err := f.database.StartRun(f.ctx, f.rest.ID, StartRunInput{ID: "run_theirs", Kind: "agent", DeviceID: memoryDevice, ContinuesRunID: "run_child", Given: permit.Open()}); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("going on with another person's run = %v", err)
	}
	f.bot(t, f.crew, "bot_goes_on")
	f.botJob(t, f.crew, "bot_goes_on", "job_goes_on", nil)
	if _, err := f.startBot(f.crew, "bot_goes_on", "job_goes_on", func(in *StartRunInput) { in.ContinuesRunID = "run_child" }); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("a Bot goes on with an ordinary agent's job = %v", err)
	}

	used := 60 * 10
	if _, err := f.database.UpdateRun(f.ctx, f.crew.ID, "run_child_2", memoryDevice, RunPatch{SecondsUsed: &used}); err != nil {
		t.Fatal(err)
	}
	if _, err := start(StartRunInput{ID: "run_child_4", ContinuesRunID: "run_child_3", Given: permit.Open()}); !errors.Is(err, ErrRunLimit) {
		t.Fatalf("going on after the limit = %v", err)
	}
	if _, err := f.database.AllowRun(f.ctx, next, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}); !errors.Is(err, ErrRunLimit) {
		t.Fatalf("a call after the limit = %v", err)
	}
	if err := f.database.StopRun(f.ctx, f.crew.ID, "run_top"); err != nil {
		t.Fatal(err)
	}
	if _, err := start(StartRunInput{ID: "run_child_5", ContinuesRunID: "run_child", Given: permit.Open()}); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("going on after a Stop = %v", err)
	}
	// The first child had ended by itself before. It says so, and that its family was stopped.
	if ended := f.runNow(t, f.crew, "run_child"); ended.State != "done" || !ended.Stopped {
		t.Fatalf("the child that had ended = %+v", ended)
	}
	if raw, err := json.Marshal(f.runNow(t, f.crew, "run_child_2")); err != nil || !json.Valid(raw) {
		t.Fatal(err)
	} else {
		var answer map[string]any
		_ = json.Unmarshal(raw, &answer)
		if answer["state"] != "stopped" || answer["stopped"] != true || answer["root_run_id"] != "run_top" || answer["parent_run_id"] != "run_top" || answer["depth"] != 1.0 {
			t.Fatalf("what a client sees of it = %s", raw)
		}
	}
}

func TestStoppingOnlyABranch(t *testing.T) {
	f := newRolesFixture(t, "run-branch")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.run(t, f.crew, "run_a", "")
	f.run(t, f.crew, "run_b", "run_a")
	f.run(t, f.crew, "run_b_under", "run_b")
	f.run(t, f.crew, "run_c", "run_a")
	later, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_b_later", Kind: "agent", DeviceID: memoryDevice, ContinuesRunID: "run_b", Given: permit.Open()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.StopRunBranch(f.ctx, f.rest.ID, "run_b"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("another person stops it = %v", err)
	}
	if err := f.database.StopRunBranch(f.ctx, f.crew.ID, "run_b"); err != nil {
		t.Fatal(err)
	}
	for id, stopped := range map[string]bool{"run_a": false, "run_c": false, "run_b": true, "run_b_under": true, "run_b_later": true} {
		if got := f.runNow(t, f.crew, id); got.Stopped != stopped || (got.State == "stopped") != stopped {
			t.Errorf("%s after stopping the branch = %s, stopped %v", id, got.State, got.Stopped)
		}
	}
	if _, err := f.database.VerifyRunPass(f.ctx, later.Pass.Token); !errors.Is(err, ErrRunPassInvalid) {
		t.Fatalf("the pass of a stopped run = %v", err)
	}
	if _, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_b_child", Kind: "agent", DeviceID: memoryDevice, ParentRunID: "run_b", Given: permit.Open()}); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("starting under the stopped branch = %v", err)
	}
	f.run(t, f.crew, "run_d", "run_a")
}

func TestStopAndStartRace(t *testing.T) {
	f := newRolesFixture(t, "run-race")
	f.confirmDevice(t, f.crew, memoryDevice)
	for round := range 6 {
		root := fmt.Sprintf("race_%d", round)
		f.run(t, f.crew, root, "")
		var wait sync.WaitGroup
		begin := make(chan struct{})
		failed := make(chan error, 40)
		for n := range 24 {
			wait.Go(func() {
				<-begin
				in := StartRunInput{ID: fmt.Sprintf("%s_child_%d", root, n), Kind: "agent", DeviceID: memoryDevice, ParentRunID: root, Given: permit.Open()}
				if n%2 == 0 {
					in.ParentRunID, in.ContinuesRunID = "", root
				}
				if _, err := f.database.StartRun(f.ctx, f.crew.ID, in); err != nil && !errors.Is(err, ErrRunStopped) {
					failed <- err
				}
			})
		}
		wait.Go(func() {
			<-begin
			time.Sleep(time.Duration(round) * time.Millisecond)
			if err := f.database.StopRun(f.ctx, f.crew.ID, root); err != nil {
				failed <- err
			}
		})
		close(begin)
		wait.Wait()
		close(failed)
		for err := range failed {
			t.Fatal(err)
		}
		if left := f.count(t, `SELECT count(*) FROM owner_runs r LEFT JOIN owner_run_passes p ON p.run_id=r.id AND p.revoked_at IS NULL
			WHERE r.root_run_id=$1 AND (r.state='running' OR r.stopped_at IS NULL OR p.run_id IS NOT NULL)`, root); left != 0 {
			t.Fatalf("round %d left %d runs going after a Stop", round, left)
		}
	}
}

func TestARunWhoseComputerSleptComesBack(t *testing.T) {
	f := newRolesFixture(t, "run-slept")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	f.bot(t, f.crew, "bot_slept")
	asleep := func(id string) {
		t.Helper()
		f.botJob(t, f.crew, "bot_slept", id, nil)
		f.botRun(t, f.crew, "bot_slept", id, nil)
		f.exec(t, `UPDATE owner_runs SET started_at=now()-interval '3 hours' WHERE id=$1`, id)
		f.exec(t, `UPDATE owner_run_passes SET expires_at=now()-interval '2 hours' WHERE run_id=$1`, id)
		f.exec(t, `UPDATE owner_bot_jobs SET last_heartbeat_at=now()-interval '2 hours',updated_at=now()-interval '2 hours' WHERE id=$1`, id)
	}
	tidy := func() {
		t.Helper()
		now := time.Now()
		if _, err := f.database.InterruptStaleBotJobs(f.ctx, now.Add(-15*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.TidyRuns(f.ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	state := func(id, wantRun, wantJob string) {
		t.Helper()
		job, err := f.database.GetBotJob(f.ctx, f.crew.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if run := f.runNow(t, f.crew, id); run.State != wantRun || job.State != wantJob {
			t.Fatalf("%s is %s with its job %s, want %s and %s", id, run.State, job.State, wantRun, wantJob)
		}
	}
	for _, id := range []string{"job_back", "job_stopped", "job_ended", "job_later"} {
		asleep(id)
	}
	tidy()
	state("job_back", "failed", "interrupted")

	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "job_back", otherDevice); err == nil {
		t.Fatal("another computer took a lost run up")
	}
	back, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "job_back", memoryDevice)
	if err != nil || back.Run.State != "running" || back.Run.FinishedAt != nil {
		t.Fatalf("its own computer took it up = %+v, %v", back, err)
	}
	state("job_back", "running", "running")
	if run, err := f.database.VerifyRunPass(f.ctx, back.Pass.Token); err != nil || run.ID != "job_back" {
		t.Fatalf("the new pass = %+v, %v", run, err)
	}
	tidy()
	state("job_back", "running", "running")

	// A Stop reaches a run that only seemed to be over, and then it stays over.
	if err := f.database.StopRun(f.ctx, f.crew.ID, "job_stopped"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "job_stopped", memoryDevice); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("a stopped run came back = %v", err)
	}
	if job, err := f.database.GetBotJob(f.ctx, f.crew.ID, "job_stopped"); err != nil || job.State != "stopped" {
		t.Fatalf("the job of the stopped run = %+v, %v", job, err)
	}
	// So does one whose computer said how it ended.
	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_ended", CompleteBotJobInput{State: "failed", StopReason: "The site was down"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "job_ended", memoryDevice); err == nil {
		t.Fatal("a run came back after its computer ended it")
	}
	// The conversation went on with another job, and it does one at a time.
	f.botJob(t, f.crew, "bot_slept", "job_next", func(in *CreateBotJobInput) { in.SessionID = "talk_job_later" })
	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "job_later", memoryDevice); !errors.Is(err, ErrBotBusy) {
		t.Fatalf("a run came back into a busy conversation = %v", err)
	}
	state("job_later", "failed", "interrupted")

	// A run that ended by itself stays ended, whatever the tidy job does.
	f.run(t, f.crew, "run_done", "")
	if _, err := f.database.UpdateRun(f.ctx, f.crew.ID, "run_done", memoryDevice, RunPatch{State: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "run_done", memoryDevice); err == nil {
		t.Fatal("a run that was done got a new pass")
	}
}

func TestEndingAJobNeverUndoesAStop(t *testing.T) {
	f := newRolesFixture(t, "job-ends")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_ends")
	finish := func(id string) *OwnerBotJob {
		t.Helper()
		job, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, id, CompleteBotJobInput{State: "completed", WorkingSeconds: 60, CostCents: 5})
		if err != nil {
			t.Fatalf("CompleteBotJobWithReport(%s) = %v", id, err)
		}
		return job
	}
	used := func() int {
		return f.count(t, `SELECT COALESCE(sum(working_seconds),0) FROM owner_bot_usage_daily WHERE owner_user_id=$1`, f.crew.ID)
	}
	f.botJob(t, f.crew, "bot_ends", "job_1", nil)
	f.botRun(t, f.crew, "bot_ends", "job_1", nil)
	if err := f.database.StopRun(f.ctx, f.crew.ID, "job_1"); err != nil {
		t.Fatal(err)
	}
	if job := finish("job_1"); job.State != "stopped" {
		t.Fatalf("ending a stopped job = %s", job.State)
	}
	if run := f.runNow(t, f.crew, "job_1"); run.State != "stopped" || !run.Stopped {
		t.Fatalf("its run = %+v", run)
	}
	f.botJob(t, f.crew, "bot_ends", "job_2", nil)
	before := used()
	var wait sync.WaitGroup
	for range 20 {
		wait.Go(func() {
			if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_2", CompleteBotJobInput{State: "completed", WorkingSeconds: 60}); err != nil {
				t.Errorf("ending it again = %v", err)
			}
		})
	}
	wait.Wait()
	if got := used() - before; got != 60 {
		t.Fatalf("ending one job 20 times counted %d seconds, want 60", got)
	}

	// Stop and the end reach the server at once. Whoever is first, a Stop that got through holds.
	for round := range 8 {
		id := fmt.Sprintf("job_race_%d", round)
		f.botJob(t, f.crew, "bot_ends", id, nil)
		f.botRun(t, f.crew, "bot_ends", id, nil)
		wait.Go(func() { _ = f.database.StopRun(f.ctx, f.crew.ID, id) })
		wait.Go(func() {
			_, _ = f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, id, CompleteBotJobInput{State: "completed"})
		})
		wait.Wait()
		job, err := f.database.GetBotJob(f.ctx, f.crew.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		if run := f.runNow(t, f.crew, id); !run.Stopped || (run.State == "stopped") != (job.State == "stopped") || run.State == "running" {
			t.Fatalf("round %d ended as %+v with its job %s", round, run, job.State)
		}
	}
}
