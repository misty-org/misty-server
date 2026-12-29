package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (f rolesFixture) automation(t *testing.T, botID, id string, change func(*CreateBotAutomationInput)) *BotAutomation {
	t.Helper()
	in := CreateBotAutomationInput{ID: id, BotID: botID, DeviceID: memoryDevice, Name: "Mornings", CronExpr: "0 9 * * *", Timezone: "UTC", Prompt: "Look at the invoices"}
	if change != nil {
		change(&in)
	}
	made, err := f.database.CreateBotAutomation(f.ctx, f.crew.ID, in)
	if err != nil {
		t.Fatalf("CreateBotAutomation(%s) = %v", id, err)
	}
	return made
}

func (f rolesFixture) automationNow(t *testing.T, id string) *BotAutomation {
	t.Helper()
	found, err := f.database.GetBotAutomation(f.ctx, f.crew.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// atOnce runs something many times at once and counts how often it worked. Every other time has to fail with refusal.
func atOnce(t *testing.T, times int, refusal error, do func(n int) error) int {
	t.Helper()
	var wait sync.WaitGroup
	var worked atomic.Int64
	begin := make(chan struct{})
	for n := range times {
		wait.Go(func() {
			<-begin
			if err := do(n); err == nil {
				worked.Add(1)
			} else if !errors.Is(err, refusal) {
				t.Errorf("one of %d at once = %v", times, err)
			}
		})
	}
	close(begin)
	wait.Wait()
	return int(worked.Load())
}

func TestRunNowReallyRunsOnce(t *testing.T) {
	f := newRolesFixture(t, "auto-now")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	f.bot(t, f.crew, "bot_now")
	off := false
	f.automation(t, "bot_now", "auto_1", func(in *CreateBotAutomationInput) { in.Enabled = &off })

	// Asked for many times while the computer is away, it is one run that waits.
	ids := make([]string, 30)
	if worked := atOnce(t, len(ids), nil, func(n int) error {
		run, err := f.database.RunBotAutomationNow(f.ctx, f.crew.ID, "auto_1")
		if err == nil {
			ids[n] = run.ID
		}
		return err
	}); worked != len(ids) {
		t.Fatalf("%d of %d worked", worked, len(ids))
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("two runs wait: %s and %s", ids[0], id)
		}
	}
	if asked := f.automationNow(t, "auto_1"); asked.RunRequestedAt == nil {
		t.Fatal("the automation doesn't say that a run waits")
	}
	if _, err := f.database.RecordAutomationRunResult(f.ctx, f.crew.ID, ids[0], AutomationRunResultInput{State: "completed"}); !errors.Is(err, ErrOwnerSyncConflict) {
		t.Fatalf("a result before it began = %v", err)
	}
	if _, err := f.database.ClaimRequestedAutomationRun(f.ctx, f.crew.ID, "auto_1", otherDevice); !errors.Is(err, ErrAutomationWrongDevice) {
		t.Fatalf("another computer claims it = %v", err)
	}
	if worked := atOnce(t, 20, ErrAutomationAlreadyClaimed, func(int) error {
		run, err := f.database.ClaimRequestedAutomationRun(f.ctx, f.crew.ID, "auto_1", memoryDevice)
		if err == nil && (run.ID != ids[0] || run.State != "running" || run.Carried == nil) {
			return fmt.Errorf("claimed %+v", run)
		}
		return err
	}); worked != 1 {
		t.Fatalf("claimed %d times", worked)
	}
	if asked := f.automationNow(t, "auto_1"); asked.RunRequestedAt != nil || asked.LastClaimedTime == nil {
		t.Fatalf("after the claim = %+v", asked)
	}

	// The result counts once, however often it arrives.
	if _, err := f.database.UpdateBotAutomation(f.ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{Enabled: new(bool)}); err != nil {
		t.Fatal(err)
	}
	atOnce(t, 20, nil, func(int) error {
		_, err := f.database.RecordAutomationRunResult(f.ctx, f.crew.ID, ids[0], AutomationRunResultInput{State: "failed", ErrorText: "The site was down"})
		return err
	})
	if got := f.automationNow(t, "auto_1"); got.ConsecutiveFailures != 1 {
		t.Fatalf("one failure counted %d times", got.ConsecutiveFailures)
	}
	if outcome, err := f.database.RecordAutomationRunResult(f.ctx, f.crew.ID, ids[0], AutomationRunResultInput{State: "completed"}); err != nil || outcome.Run.State != "failed" {
		t.Fatalf("another result later = %+v, %v", outcome, err)
	}

	// One that waits too long is let go, and so is one whose computer never says how it went.
	again, err := f.database.RunBotAutomationNow(f.ctx, f.crew.ID, "auto_1")
	if err != nil || again.ID == ids[0] {
		t.Fatalf("asking again = %+v, %v", again, err)
	}
	if _, err := f.database.CloseOldAutomationRuns(f.ctx, time.Now().Add(6*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f.automationNow(t, "auto_1").RunRequestedAt == nil {
		t.Fatal("a Run now was given up after six days")
	}
	if _, err := f.database.CloseOldAutomationRuns(f.ctx, time.Now().Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f.automationNow(t, "auto_1").RunRequestedAt != nil {
		t.Fatal("a Run now still waits after eight days")
	}
	claimed, err := f.database.ClaimAutomationRun(f.ctx, f.crew.ID, f.automation(t, "bot_now", "auto_2", nil).ID, memoryDevice, time.Now().UTC().Truncate(time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CloseOldAutomationRuns(f.ctx, time.Now().Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if runs, err := f.database.ListAutomationRuns(f.ctx, f.crew.ID, "auto_2", 10); err != nil || len(runs) != 1 || runs[0].ID != claimed.ID || runs[0].State != "failed" || runs[0].FinishedAt == nil {
		t.Fatalf("a run that never said how it went = %+v, %v", runs, err)
	}

	// Stopping every Bot takes what waits back.
	if _, err := f.database.RunBotAutomationNow(f.ctx, f.crew.ID, "auto_2"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.StopAllBots(f.ctx, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.ClaimRequestedAutomationRun(f.ctx, f.crew.ID, "auto_2", memoryDevice); err == nil {
		t.Fatal("a Run now survived stopping every Bot")
	}
}

func TestApprovingAScriptTakesItsTools(t *testing.T) {
	f := newRolesFixture(t, "auto-script")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_script")
	auto := f.automation(t, "bot_script", "auto_1", func(in *CreateBotAutomationInput) {
		in.ScriptText, in.ScriptToolsJSON = "echo one", json.RawMessage(`["web.fetch"]`)
	})
	approve := func(sha string) (*BotAutomation, error) {
		signature, err := security.SignRecord(device.present, security.DomainAutomationScript, CanonicalAutomationScriptPayload(sha), 1, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return f.database.ApproveAutomationScript(f.ctx, f.crew.ID, "auto_1", device.id, signature)
	}
	whole := func(auto *BotAutomation, text, tools string) {
		t.Helper()
		sha, _, err := ComputeAutomationScriptSHA256(auto.ScriptText, auto.ScriptToolsJSON)
		var got, want any
		_ = json.Unmarshal(auto.ScriptToolsJSON, &got)
		_ = json.Unmarshal([]byte(tools), &want)
		if err != nil || sha != auto.ScriptSHA256 || sha != auto.ScriptApprovedSHA256 || auto.ScriptText != text || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("the approved script = %q with %s (%s, approved %s)", auto.ScriptText, auto.ScriptToolsJSON, auto.ScriptSHA256, auto.ScriptApprovedSHA256)
		}
	}
	auto, err := approve(auto.ScriptSHA256)
	if err != nil {
		t.Fatal(err)
	}
	whole(auto, "echo one", `["web.fetch"]`)

	text := "echo two"
	auto, err = f.database.UpdateBotAutomation(f.ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{ActorKind: "bot", ScriptText: &text, ScriptToolsJSON: json.RawMessage(`["web.fetch","memory.search"]`)})
	if err != nil {
		t.Fatal(err)
	}
	whole(auto, "echo one", `["web.fetch"]`)
	if auto.PendingScriptText != text || len(auto.PendingScriptToolsJSON) == 0 {
		t.Fatalf("what waits for a yes = %q with %s", auto.PendingScriptText, auto.PendingScriptToolsJSON)
	}
	if _, err := approve(auto.ScriptSHA256); err == nil {
		t.Fatal("a yes to the old script let the new one through")
	}
	if auto, err = approve(auto.PendingScriptSHA256); err != nil {
		t.Fatal(err)
	}
	whole(auto, "echo two", `["web.fetch","memory.search"]`)
	if auto.PendingScriptText != "" || len(auto.PendingScriptToolsJSON) != 0 {
		t.Fatalf("something still waits: %q with %s", auto.PendingScriptText, auto.PendingScriptToolsJSON)
	}
	// Only the tools change: the script goes with them.
	if auto, err = f.database.UpdateBotAutomation(f.ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{ActorKind: "bot", ScriptToolsJSON: json.RawMessage(`["memory.search"]`)}); err != nil {
		t.Fatal(err)
	}
	if auto, err = approve(auto.PendingScriptSHA256); err != nil {
		t.Fatal(err)
	}
	whole(auto, "echo two", `["memory.search"]`)
}

func TestAnAutomationKeepsWhereItsWordsCameFrom(t *testing.T) {
	f := newRolesFixture(t, "auto-carried")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_carried")
	other := f.secondSpace(t, "Elsewhere")
	f.setRules(t, other.ID, agentrules.Tasks, allYes)

	f.botJob(t, f.crew, "bot_carried", "job_writes", nil)
	writer := f.botRun(t, f.crew, "bot_carried", "job_writes", nil)
	f.readRules(t, writer, f.space.ID, agentrules.Tasks)
	f.readRules(t, writer, "", agentrules.Bots)
	if _, err := f.database.SpaceTasks(f.asRun(t, writer, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}), f.crew.ID, f.space.ID, SpaceTaskQuery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CheckRun(f.ctx, writer, RunRequest{Tool: "agents.start", OutsideText: true}); err != nil {
		t.Fatal(err)
	}
	ctx := WithRunAccess(f.ctx, NewRunAccess(writer))
	made, err := f.database.CreateBotAutomation(ctx, f.crew.ID, CreateBotAutomationInput{ID: "auto_1", BotID: "bot_carried", DeviceID: memoryDevice,
		Name: "Mornings", CronExpr: "0 9 * * *", Timezone: "UTC", Prompt: "Copy the tasks", CreatorKind: "bot"})
	if err != nil || !made.Carried.Outside || len(made.Carried.Labels) == 0 {
		t.Fatalf("what it carries = %+v, %v", made, err)
	}

	// Its own run starts with that, so writing to the other Space asks first.
	run, err := f.database.ClaimAutomationRun(f.ctx, f.crew.ID, "auto_1", memoryDevice, time.Now().UTC().Truncate(time.Minute), 0)
	if err != nil || run.Carried == nil || !run.Carried.Outside {
		t.Fatalf("the run to do = %+v, %v", run, err)
	}
	f.botJob(t, f.crew, "bot_carried", "job_does", func(in *CreateBotJobInput) { in.OriginKind = "automation" })
	doing := f.botRun(t, f.crew, "bot_carried", "job_does", func(in *StartRunInput) { in.AutomationRunID = run.ID })
	f.readRules(t, doing, other.ID, agentrules.Tasks)
	got := f.decided(t, doing, RunRequest{Tool: "teams.task_create", SpaceID: other.ID})
	if got.Decision != agentrules.DecidedAsk {
		t.Fatalf("the automation's run writes to another Space = %q (%s)", got.Decision, got.Reason)
	}
	if runs, err := f.database.ListAutomationRuns(f.ctx, f.crew.ID, "auto_1", 5); err != nil || runs[0].JobID != "job_does" {
		t.Fatalf("the run and its job = %+v, %v", runs, err)
	}
	f.botJob(t, f.crew, "bot_carried", "job_wrong", nil)
	if _, err := f.startBot(f.crew, "bot_carried", "job_wrong", func(in *StartRunInput) { in.AutomationRunID = "arun_nowhere" }); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("an unknown automation run = %v", err)
	}

	// Turning it off and on leaves it. A person's own words clear it.
	off := false
	if kept, err := f.database.UpdateBotAutomation(f.ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{Enabled: &off}); err != nil || !kept.Carried.Outside {
		t.Fatalf("after turning it off = %+v, %v", kept, err)
	}
	words := "Say hello"
	if mine, err := f.database.UpdateBotAutomation(f.ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{Prompt: &words}); err != nil || mine.Carried.Outside || mine.Carried.Private || len(mine.Carried.Labels) != 0 {
		t.Fatalf("after the person's own edit = %+v, %v", mine, err)
	}
	// An agent's edit adds what that agent had read.
	words = "Copy the tasks again"
	if theirs, err := f.database.UpdateBotAutomation(ctx, f.crew.ID, "auto_1", UpdateBotAutomationInput{Prompt: &words, ActorKind: "bot"}); err != nil || !theirs.Carried.Outside {
		t.Fatalf("after an agent's edit = %+v, %v", theirs, err)
	}
}

func TestTheAutomationLimitHoldsAtOnce(t *testing.T) {
	f := newRolesFixture(t, "auto-limit")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_limit")
	for n := range MaxActiveAutomationsPerBot - 2 {
		f.automation(t, "bot_limit", fmt.Sprintf("auto_%d", n), nil)
	}
	if worked := atOnce(t, 12, ErrAutomationLimit, func(n int) error {
		_, err := f.database.CreateBotAutomation(f.ctx, f.crew.ID, CreateBotAutomationInput{ID: fmt.Sprintf("auto_more_%d", n), BotID: "bot_limit",
			DeviceID: memoryDevice, Name: "More", CronExpr: "0 9 * * *", Timezone: "UTC", Prompt: "Look"})
		return err
	}); worked != 2 {
		t.Fatalf("%d more got in, want 2", worked)
	}
	// Taking one back out of the trash counts too.
	if err := f.database.SoftDeleteBotAutomation(f.ctx, f.crew.ID, "auto_0"); err != nil {
		t.Fatal(err)
	}
	f.automation(t, "bot_limit", "auto_last", nil)
	if _, err := f.database.RestoreBotAutomation(f.ctx, f.crew.ID, "auto_0"); !errors.Is(err, ErrAutomationLimit) {
		t.Fatalf("restoring past the limit = %v", err)
	}
}

func TestAgentsOnlyRestoreWhatTheyPutInTheTrash(t *testing.T) {
	f := newRolesFixture(t, "trash-own")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_trash")
	f.botJob(t, f.crew, "bot_trash", "job_trash", nil)
	agent := WithRunAccess(f.ctx, NewRunAccess(f.botRun(t, f.crew, "bot_trash", "job_trash", nil)))
	for _, id := range []string{"mine", "theirs"} {
		f.automation(t, "bot_trash", "auto_"+id, nil)
		if _, err := f.database.CreatePage(f.ctx, f.crew.ID, CreateOwnerPageInput{ID: "page_" + id, BotID: "bot_trash", Title: "Report", Body: "Words"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(f.database.SoftDeleteBotAutomation(f.ctx, f.crew.ID, "auto_mine"), f.database.TrashPage(f.ctx, f.crew.ID, "page_mine"),
		f.database.SoftDeleteBotAutomation(agent, f.crew.ID, "auto_theirs"), f.database.TrashPage(agent, f.crew.ID, "page_theirs")); err != nil {
		t.Fatal(err)
	}
	// Deleting what the person deleted already doesn't make it the agent's.
	if err := errors.Join(f.database.SoftDeleteBotAutomation(agent, f.crew.ID, "auto_mine"), f.database.TrashPage(agent, f.crew.ID, "page_mine")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RestoreBotAutomation(agent, f.crew.ID, "auto_mine"); !errors.Is(err, ErrNotYoursToRestore) {
		t.Fatalf("an agent restores the person's automation = %v", err)
	}
	if _, err := f.database.RestorePage(agent, f.crew.ID, "page_mine"); !errors.Is(err, ErrNotYoursToRestore) {
		t.Fatalf("an agent restores the person's page = %v", err)
	}
	if got, err := f.database.RestoreBotAutomation(agent, f.crew.ID, "auto_theirs"); err != nil || got.DeletedAt != nil {
		t.Fatalf("an agent takes its own back = %+v, %v", got, err)
	}
	if got, err := f.database.RestorePage(agent, f.crew.ID, "page_theirs"); err != nil || got.TrashedAt != nil {
		t.Fatalf("an agent takes its own page back = %+v, %v", got, err)
	}
	if _, err := f.database.RestoreBotAutomation(f.ctx, f.crew.ID, "auto_mine"); err != nil {
		t.Fatalf("the person restores = %v", err)
	}
	if got, err := f.database.RestorePage(f.ctx, f.crew.ID, "page_mine"); err != nil || got.TrashedAt != nil {
		t.Fatalf("the person restores a page = %+v, %v", got, err)
	}
}
