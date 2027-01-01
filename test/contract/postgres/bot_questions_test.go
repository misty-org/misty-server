package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (f rolesFixture) question(t *testing.T, id string) *OwnerBotQuestion {
	t.Helper()
	question, err := f.database.GetBotQuestion(f.ctx, f.crew.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return question
}

func TestAQuestionWaitsForALateAnswer(t *testing.T) {
	f := newRolesFixture(t, "ask-late")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, asksAll)
	run := f.run(t, f.crew, "run_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Tasks)
	create := RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID}
	asks := func(ttl time.Duration, kind string) *OwnerBotQuestion {
		t.Helper()
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: run.ID, Kind: kind, Action: "teams.task_create", Summary: "May I?", SpaceID: f.space.ID, TTL: ttl})
		if err != nil {
			t.Fatal(err)
		}
		return question
	}
	for _, wait := range []struct {
		kind      string
		ttl, want time.Duration
	}{{"approval", 0, 10 * time.Minute}, {"sign_in", 0, 30 * time.Minute}, {"approval", 24 * time.Hour, 24 * time.Hour}, {"approval", 90 * time.Hour, 24 * time.Hour}} {
		if got := time.Until(asks(wait.ttl, wait.kind).ExpiresAt); got > wait.want+time.Minute || got < wait.want-time.Minute {
			t.Errorf("a %s question for %s waits %s, want %s", wait.kind, wait.ttl, got, wait.want)
		}
	}

	once, always := asks(24*time.Hour, "approval"), asks(24*time.Hour, "approval")
	gone := asks(24*time.Hour, "approval")
	// The run ends, and its questions stay open.
	if _, err := f.database.UpdateRun(f.ctx, f.crew.ID, run.ID, memoryDevice, RunPatch{State: "done"}); err != nil {
		t.Fatal(err)
	}
	if got := f.question(t, once.ID); got.State != "pending" {
		t.Fatalf("a question of a run that ended = %s", got.State)
	}
	f.answer(t, f.crew, device, once.ID, "allowed_once")
	f.answer(t, f.crew, device, always.ID, "allowed_run")

	// The answer counts for the run that goes on with the job, and not for anyone else's.
	started, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: "run_2", Kind: "agent", DeviceID: memoryDevice, ContinuesRunID: run.ID, Given: permit.Open()})
	if err != nil {
		t.Fatal(err)
	}
	later, stranger := started.Run, f.run(t, f.crew, "run_3", "")
	for _, each := range []*OwnerRun{later, stranger} {
		f.readRules(t, each, f.space.ID, agentrules.Tasks)
	}
	with := func(run *OwnerRun, questionID string) *RunDecision {
		request := create
		request.Approval = questionID
		return f.decided(t, run, request)
	}
	if got := with(stranger, once.ID); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("another family uses the yes = %q", got.Decision)
	}
	first := with(later, once.ID)
	if first.Decision != agentrules.DecidedYes {
		t.Fatalf("the later run uses the yes = %q (%s)", first.Decision, first.Reason)
	}
	if got := with(later, once.ID); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("a yes for once, twice = %q", got.Decision)
	}
	// Nothing came of the change, so its yes is still there.
	if err := f.database.ForgiveRun(f.ctx, first); err != nil {
		t.Fatal(err)
	}
	if got := with(later, once.ID); got.Decision != agentrules.DecidedYes {
		t.Fatalf("a yes that was given back = %q", got.Decision)
	}
	for range 3 {
		if got := with(later, always.ID); got.Decision != agentrules.DecidedYes {
			t.Fatalf("a yes for the whole run, again = %q", got.Decision)
		}
	}
	if err := f.database.StopRun(f.ctx, f.crew.ID, later.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.question(t, gone.ID); got.State != "canceled" {
		t.Fatalf("a question of a stopped family = %s", got.State)
	}
	signature, err := security.SignRecord(device.present, security.DomainApprovalAnswer, CanonicalApprovalAnswerPayload(gone.ID, "allowed_run"), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AnswerBotQuestion(f.ctx, f.crew.ID, gone.ID, AnswerBotQuestionInput{Decision: "allowed_run", DeviceID: device.id, AnswerSignature: signature}); !errors.Is(err, ErrQuestionAlreadyAnswered) {
		t.Fatalf("answering after the Stop = %v", err)
	}
}

func TestAYesForOnceIsUsedOnceAtOnce(t *testing.T) {
	f := newRolesFixture(t, "ask-once")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, asksAll)
	run := f.run(t, f.crew, "run_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Tasks)
	question := f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	f.answer(t, f.crew, device, question.ID, "allowed_once")
	refused := errors.New("asked again")
	if worked := atOnce(t, 30, refused, func(int) error {
		got, err := f.database.AllowRun(f.ctx, run, RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID, Approval: question.ID})
		if err == nil && got.Decision != agentrules.DecidedYes {
			return refused
		}
		return err
	}); worked != 1 {
		t.Fatalf("a yes for once let %d through", worked)
	}
}

func TestARunTakesItsQuestionBack(t *testing.T) {
	f := newRolesFixture(t, "ask-back")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_back")
	f.botJob(t, f.crew, "bot_back", "job_1", nil)
	run := f.botRun(t, f.crew, "bot_back", "job_1", nil)
	child := f.run(t, f.crew, "run_child", run.ID)
	stranger := f.run(t, f.crew, "run_stranger", "")
	asRun := func(run *OwnerRun, questionID string) (*OwnerBotQuestion, error) {
		return f.database.WithdrawBotQuestion(WithRunAccess(f.ctx, NewRunAccess(run)), f.crew.ID, questionID)
	}
	jobState := func() string {
		job, err := f.database.GetBotJob(f.ctx, f.crew.ID, "job_1")
		if err != nil {
			t.Fatal(err)
		}
		return job.State
	}
	one, two := f.ask(t, f.crew, run, "teams.task_create", f.space.ID), f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	if jobState() != "waiting" {
		t.Fatalf("a job with questions = %s", jobState())
	}
	if _, err := asRun(stranger, one.ID); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("another family takes it back = %v", err)
	}
	if _, err := f.database.WithdrawBotQuestion(f.ctx, f.crew.ID, one.ID); err == nil {
		t.Fatal("someone without a run took a question back")
	}
	events, stop, err := f.database.SubscribeAccountEvents(f.ctx, f.crew.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if got, err := asRun(child, one.ID); err != nil || got.State != "canceled" || got.AnsweredAt == nil {
		t.Fatalf("its family takes it back = %+v, %v", got, err)
	}
	// Every screen that shows its card hears of it.
	for told, late := false, time.After(20*time.Second); !told; {
		select {
		case event := <-events:
			told = event.Topic == AccountTopicBotQuestion && event.ID == one.ID && event.UserID == f.crew.ID
		case <-late:
			t.Fatal("nobody hears that the question is gone")
		}
	}
	if jobState() != "waiting" {
		t.Fatal("the job goes on although another question waits")
	}
	if _, err := asRun(run, two.ID); err != nil || jobState() != "running" {
		t.Fatalf("after the last one = %v, the job is %s", err, jobState())
	}
	if got, err := asRun(run, one.ID); err != nil || got.State != "canceled" {
		t.Fatalf("taking it back twice = %+v, %v", got, err)
	}
	answered := f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	f.answer(t, f.crew, device, answered.ID, "allowed_run")
	if got, err := asRun(run, answered.ID); err != nil || got.State != "allowed_run" {
		t.Fatalf("taking back one that was answered = %+v, %v", got, err)
	}
	if open, err := f.database.ListPendingBotQuestions(f.ctx, f.crew.ID, ""); err != nil || len(open) != 0 {
		t.Fatalf("still open = %+v, %v", open, err)
	}
}

func TestASpaceAddedLateCountsForTheWholeJob(t *testing.T) {
	f := newRolesFixture(t, "ask-space")
	device := f.signingDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	f.bot(t, f.crew, "bot_space")
	f.exec(t, `UPDATE owner_bots SET card_json=jsonb_build_object('allowed_spaces',jsonb_build_array($2::text)) WHERE id=$1`, "bot_space", f.space.ID)
	f.botJob(t, f.crew, "bot_space", "job_1", nil)
	first := f.botRun(t, f.crew, "bot_space", "job_1", nil)
	if !slices.Equal(first.SpaceIDs, []string{f.space.ID}) {
		t.Fatalf("a Bot with one Space on its card = %v", first.SpaceIDs)
	}
	question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: first.ID, BotID: "bot_space", JobID: "job_1", Action: "bots.add_space", Summary: "May I work there?",
		DetailsJSON: json.RawMessage(`{"add":{"spaces":["` + other.ID + `"]}}`), TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_1", CompleteBotJobInput{State: "completed"}); err != nil {
		t.Fatal(err)
	}
	f.botJob(t, f.crew, "bot_space", "job_2", nil)
	f.botRun(t, f.crew, "bot_space", "job_2", func(in *StartRunInput) { in.ContinuesRunID = "job_1" })
	f.answer(t, f.crew, device, question.ID, "allowed_run")
	if later := f.runNow(t, f.crew, "job_2"); !later.AllowsSpace(other.ID) {
		t.Fatalf("the later run of the job = %v", later.SpaceIDs)
	}
	f.botJob(t, f.crew, "bot_space", "job_3", nil)
	if after := f.botRun(t, f.crew, "bot_space", "job_3", func(in *StartRunInput) { in.ContinuesRunID = "job_2" }); !after.AllowsSpace(other.ID) {
		t.Fatalf("the one after that = %v", after.SpaceIDs)
	}
	f.botJob(t, f.crew, "bot_space", "job_4", nil)
	if fresh := f.botRun(t, f.crew, "bot_space", "job_4", nil); fresh.AllowsSpace(other.ID) {
		t.Fatalf("another job = %v", fresh.SpaceIDs)
	}
}

func TestAQuestionNamesTheComputerThatAsks(t *testing.T) {
	f := newRolesFixture(t, "ask-where")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	asks := func(in CreateBotQuestionInput) *OwnerBotQuestion {
		t.Helper()
		in.Action, in.Summary = "teams.task_create", "May I?"
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		return question
	}
	want := map[string]string{}
	for _, computer := range []string{memoryDevice, otherDevice} {
		id := "run_on_" + computer
		if _, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: id, Kind: "agent", DeviceID: computer, Given: permit.Open()}); err != nil {
			t.Fatal(err)
		}
		want[asks(CreateBotQuestionInput{RunID: id}).ID] = computer
	}
	// A computer that doesn't register runs yet asks for a Bot's job.
	f.bot(t, f.crew, "bot_where")
	f.exec(t, `UPDATE owner_bots SET default_device_id=$1 WHERE id='bot_where'`, otherDevice)
	if _, err := f.database.CreateBotJob(f.ctx, f.crew.ID, CreateBotJobInput{ID: "job_where", BotID: "bot_where", SessionID: "s", DeviceID: otherDevice, State: "running", Title: "Job"}); err != nil {
		t.Fatal(err)
	}
	want[asks(CreateBotQuestionInput{BotID: "bot_where", JobID: "job_where"}).ID] = otherDevice

	pending, err := f.database.ListPendingBotQuestions(f.ctx, f.crew.ID, "")
	if err != nil || len(pending) != len(want) {
		t.Fatalf("open questions = %d, %v", len(pending), err)
	}
	for _, question := range pending {
		if question.DeviceID != want[question.ID] || f.question(t, question.ID).DeviceID != want[question.ID] {
			t.Errorf("%s of %s asks from %q, want %q", question.ID, question.RunID, question.DeviceID, want[question.ID])
		}
	}
	waiting, err := f.database.Waiting(f.ctx, f.crew.ID)
	if err != nil || len(waiting) != len(want) {
		t.Fatalf("what waits = %d, %v", len(waiting), err)
	}
	for _, item := range waiting {
		if item.Question.DeviceID != want[item.ID] {
			t.Errorf("what waits says %q, want %q", item.Question.DeviceID, want[item.ID])
		}
	}
	// It stays the same when another device answers, and is empty when the run is long gone.
	for id, computer := range want {
		f.answer(t, f.crew, device, id, "allowed_once")
		if got := f.question(t, id); got.DeviceID != computer || got.AnsweredByDeviceID != memoryDevice {
			t.Errorf("answered, %s says %q and %q", id, got.DeviceID, got.AnsweredByDeviceID)
		}
	}
	f.exec(t, `DELETE FROM owner_runs`)
	f.exec(t, `DELETE FROM owner_bot_jobs`)
	for id := range want {
		if got := f.question(t, id); got.DeviceID != "" {
			t.Errorf("%s of a run that is gone says %q", id, got.DeviceID)
		}
	}
}

func TestAYesForAChatOrForAlwaysOutlivesItsRun(t *testing.T) {
	f := newRolesFixture(t, "ask-lasting")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Tasks, asksAll)
	start := func(id, chat string) *OwnerRun {
		t.Helper()
		started, err := f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: id, Kind: "agent", DeviceID: memoryDevice, SessionID: chat, Given: permit.Open()})
		if err != nil {
			t.Fatal(err)
		}
		f.readRules(t, started.Run, f.space.ID, agentrules.Tasks)
		return started.Run
	}
	first := start("run_first", "chat_1")
	said := func(answer string) string {
		t.Helper()
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: first.ID, Action: "teams.task_create", Summary: "May I?", SpaceID: f.space.ID, TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		f.answer(t, f.crew, device, question.ID, answer)
		return question.ID
	}
	once, chat, always := said("allowed_once"), said("allowed_run"), said("allowed_always")
	sameChat, otherChat, noChat := start("run_same", "chat_1"), start("run_other", "chat_2"), start("run_none", "")
	for _, want := range []struct {
		name, question string
		run            *OwnerRun
		decision       string
	}{
		{"once, in the same chat", once, sameChat, string(agentrules.DecidedAsk)},
		{"for the chat, in the same chat", chat, sameChat, string(agentrules.DecidedYes)},
		{"for the chat, in another chat", chat, otherChat, string(agentrules.DecidedAsk)},
		{"for the chat, outside any chat", chat, noChat, string(agentrules.DecidedAsk)},
		{"always, in another chat", always, otherChat, string(agentrules.DecidedYes)},
	} {
		got := f.decided(t, want.run, RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID, Approval: want.question})
		if string(got.Decision) != want.decision {
			t.Errorf("a yes %s = %q, want %q (%s)", want.name, got.Decision, want.decision, got.Reason)
		}
	}
}
