package db

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// answer says yes or no to a question the way the owner's own device does.
func (f rolesFixture) answer(t *testing.T, of *User, device signingDevice, questionID, decision string) {
	t.Helper()
	signature, err := security.SignRecord(device.present, security.DomainApprovalAnswer, CanonicalApprovalAnswerPayload(questionID, decision), 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AnswerBotQuestion(f.ctx, of.ID, questionID, AnswerBotQuestionInput{Decision: decision, DeviceID: device.id, AnswerSignature: signature}); err != nil {
		t.Fatalf("AnswerBotQuestion(%s) = %v", decision, err)
	}
}

func (f rolesFixture) ask(t *testing.T, of *User, run *OwnerRun, tool, spaceID string) *OwnerBotQuestion {
	t.Helper()
	question, err := f.database.CreateBotQuestion(f.ctx, of.ID, CreateBotQuestionInput{RunID: run.ID, Action: tool, Summary: "May I?", SpaceID: spaceID})
	if err != nil {
		t.Fatalf("CreateBotQuestion(%s) = %v", tool, err)
	}
	return question
}

func (f rolesFixture) secondSpace(t *testing.T, name string) *Space {
	t.Helper()
	space := createTestSpace(t, f.database, f.ctx, f.owner.ID, name)
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, space.ID, f.crew.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, f.crew.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	return space
}

// What a Space says that wants to be asked.
const asksAll = `{"change":{"create":"ask","edit":"ask","organize":"ask"}}`

const allYes = `{"change":{"create":"yes","edit":"yes","organize":"yes"}}`

func TestWhatOneAgentReadHoldsForItsWholeFamily(t *testing.T) {
	f := newRolesFixture(t, "run-family")
	f.confirmDevice(t, f.crew, memoryDevice)
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	f.say(t, f.rest, direct.ID, "Between us")
	other := f.secondSpace(t, "Elsewhere")
	f.setRules(t, f.space.ID, agentrules.Tasks, allYes)
	f.setRules(t, other.ID, agentrules.Tasks, allYes)
	create := func(spaceID string) RunRequest { return RunRequest{Tool: "teams.task_create", SpaceID: spaceID} }

	parent := f.run(t, f.crew, "run_parent", "")
	child := f.run(t, f.crew, "run_child", parent.ID)
	alone := f.run(t, f.crew, "run_alone", "")
	if child.RootRunID != parent.ID || child.Depth != 1 {
		t.Fatalf("the child = %+v", child)
	}
	for _, run := range []*OwnerRun{parent, child, alone} {
		f.readRules(t, run, f.space.ID, agentrules.Tasks, agentrules.Social)
		f.readRules(t, run, other.ID, agentrules.Tasks)
	}
	if got := f.decided(t, parent, create(f.space.ID)); got.Decision != agentrules.DecidedYes {
		t.Fatalf("before anything was read = %q (%s)", got.Decision, got.Reason)
	}

	// The child reads this Space's tasks and can still write here, but carrying them to the other Space asks first.
	if _, err := f.database.SpaceTasks(f.asRun(t, child, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}), f.crew.ID, f.space.ID, SpaceTaskQuery{}); err != nil {
		t.Fatal(err)
	}
	if got := f.decided(t, parent, create(f.space.ID)); got.Decision != agentrules.DecidedYes {
		t.Fatalf("writing where it was read = %q (%s)", got.Decision, got.Reason)
	}
	got := f.decided(t, parent, create(other.ID))
	if got.Decision != agentrules.DecidedAsk || len(got.From) != 1 || got.From[0].SpaceID != f.space.ID || got.From[0].Page != agentrules.Tasks || got.From[0].Private {
		t.Fatalf("the parent carries what its child read = %q from %+v", got.Decision, got.From)
	}

	// Then it reads a direct message. Now nothing leaves its owner without a yes, whoever of the family tries.
	ctx := f.asRun(t, child, RunRequest{Tool: "spaces.messages_read", SpaceID: f.space.ID, Places: map[string][]string{"channel": {direct.ID}}})
	if messages, err := f.database.SpaceConversationMessages(ctx, f.crew.ID, f.space.ID, direct.ID, 0, 10); err != nil || len(messages) != 1 {
		t.Fatalf("the child reads the direct chat = %v, %v", messages, err)
	}
	for _, run := range []*OwnerRun{parent, child} {
		got := f.decided(t, run, create(f.space.ID))
		if got.Decision != agentrules.DecidedAsk || !slices.ContainsFunc(got.From, func(source agentrules.Source) bool { return source.Private && source.Page == agentrules.Social }) {
			t.Fatalf("%s after a direct message = %q from %+v", run.ID, got.Decision, got.From)
		}
	}
	if got := f.decided(t, alone, create(f.space.ID)); got.Decision != agentrules.DecidedYes {
		t.Fatalf("another family = %q (%s)", got.Decision, got.Reason)
	}
}

func TestAYesIsForWhatWasAsked(t *testing.T) {
	f := newRolesFixture(t, "run-yes")
	device := f.signingDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	f.setRules(t, f.space.ID, agentrules.Tasks, asksAll)
	f.setRules(t, other.ID, agentrules.Tasks, asksAll)
	run, stranger := f.run(t, f.crew, "run_1", ""), f.run(t, f.crew, "run_2", "")
	for _, each := range []*OwnerRun{run, stranger} {
		f.readRules(t, each, f.space.ID, agentrules.Tasks, agentrules.Social)
		f.readRules(t, each, other.ID, agentrules.Tasks)
	}
	request := RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID}
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("with no question = %q", got.Decision)
	}
	question := f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	if question.Page != agentrules.Tasks || question.Rule != "create" || question.SpaceID != f.space.ID || question.SessionID != run.SessionID {
		t.Fatalf("the question = %+v", question)
	}
	request.Approval = question.ID
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("before an answer = %q", got.Decision)
	}
	f.answer(t, f.crew, device, question.ID, "allowed_once")
	for name, test := range map[string]struct {
		run     *OwnerRun
		request RunRequest
	}{
		"another family": {stranger, request},
		"another rule":   {run, RunRequest{Tool: "teams.create", SpaceID: f.space.ID, Approval: question.ID}},
		"another Space":  {run, RunRequest{Tool: "teams.task_create", SpaceID: other.ID, Approval: question.ID}},
	} {
		if got := f.decided(t, test.run, test.request); got.Decision != agentrules.DecidedAsk {
			t.Errorf("the yes also covers %s: %q", name, got.Decision)
		}
	}
	first := f.decided(t, run, request)
	if first.Decision != agentrules.DecidedYes {
		t.Fatalf("after the yes = %q (%s)", first.Decision, first.Reason)
	}
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("a yes for once worked twice: %q", got.Decision)
	}
	if err := f.database.ForgiveRun(f.ctx, first); err != nil {
		t.Fatal(err)
	}
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedYes {
		t.Fatalf("the failed request used up the yes: %q", got.Decision)
	}

	// A yes for the whole run holds until the run learns something new that would leave.
	question = f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	f.answer(t, f.crew, device, question.ID, "allowed_run")
	request.Approval = question.ID
	for range 2 {
		if got := f.decided(t, run, request); got.Decision != agentrules.DecidedYes {
			t.Fatalf("a yes for the run = %q (%s)", got.Decision, got.Reason)
		}
	}
	f.asRun(t, run, RunRequest{Tool: "teams.task_list", SpaceID: other.ID})
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedAsk || len(got.From) != 1 || got.From[0].SpaceID != other.ID {
		t.Fatalf("the yes also covers what was read since: %q from %+v", got.Decision, got.From)
	}

	// Only an answer signed with the owner's own key opens anything.
	question = f.ask(t, f.crew, run, "teams.task_create", f.space.ID)
	if _, err := f.database.AnswerBotQuestion(f.ctx, f.crew.ID, question.ID, AnswerBotQuestionInput{Decision: "allowed_once", DeviceID: device.id}); err != nil {
		t.Fatal(err)
	}
	request.Approval = question.ID
	if got := f.decided(t, run, request); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("an unsigned yes = %q", got.Decision)
	}
}

func TestSpeakingAsksWhenOthersHaveASay(t *testing.T) {
	f := newRolesFixture(t, "run-speak")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.setRules(t, f.space.ID, agentrules.Social, `{"change":{"organize":"yes"},"share_outside":"yes","changes_per_hour":0}`)
	run := f.run(t, f.crew, "run_1", "")
	f.readRules(t, run, f.space.ID, agentrules.Social)
	send := RunRequest{Tool: "spaces.message_send", SpaceID: f.space.ID}
	if got := f.decided(t, run, send); got.Decision != agentrules.DecidedYes {
		t.Fatalf("sending a message in the owner's own chat = %q", got.Decision)
	}
	run = f.runForOthers(t, f.crew, "run_2")
	if got := f.decided(t, run, send); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("sending a message for others = %q", got.Decision)
	}
	question := f.ask(t, f.crew, run, "spaces.react", f.space.ID)
	f.answer(t, f.crew, device, question.ID, "allowed_run")
	send.Approval = question.ID
	if got := f.decided(t, run, send); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("a yes to react also sends messages: %q", got.Decision)
	}
}

func TestWhatCantBeBroughtBackWaitsForItsOwner(t *testing.T) {
	f := newRolesFixture(t, "run-wall")
	device := f.signingDevice(t, f.crew, memoryDevice)
	run := f.run(t, f.crew, "run_1", "")
	remove := func(taskID, approval string) *RunDecision {
		return f.decided(t, run, RunRequest{Tool: "teams.task_delete", SpaceID: f.space.ID, Target: []string{taskID}, Approval: approval})
	}
	if got := remove("tsk_1", ""); got.Decision != agentrules.DecidedAsk {
		t.Fatalf("deleting a task in Full access = %q", got.Decision)
	}
	for _, yes := range []string{"allowed_once", "allowed_run", "allowed_always"} {
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: run.ID, Action: "teams.task_delete",
			Summary: "May I?", SpaceID: f.space.ID, DetailsJSON: []byte(`{"spaceId":"` + f.space.ID + `","taskId":"tsk_1"}`)})
		if err != nil {
			t.Fatal(err)
		}
		f.answer(t, f.crew, device, question.ID, yes)
		for name, got := range map[string]*RunDecision{
			"another task": remove("tsk_2", question.ID),
			"another tool": f.decided(t, run, RunRequest{Tool: "teams.delete", SpaceID: f.space.ID, Target: []string{"tsk_1"}, Approval: question.ID}),
		} {
			if got.Decision != agentrules.DecidedAsk {
				t.Errorf("%s also counts for %s: %q", yes, name, got.Decision)
			}
		}
		if got := remove("tsk_1", question.ID); got.Decision != agentrules.DecidedYes {
			t.Fatalf("after %s = %q (%s)", yes, got.Decision, got.Reason)
		}
		if got := remove("tsk_1", question.ID); got.Decision != agentrules.DecidedAsk {
			t.Errorf("%s works twice: %q", yes, got.Decision)
		}
	}
}

func TestADocumentCountsWithoutBeingRead(t *testing.T) {
	f := newRolesFixture(t, "run-version")
	f.confirmDevice(t, f.crew, memoryDevice)
	run := f.run(t, f.crew, "run_1", "")
	list := RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}
	f.asRun(t, run, list)
	f.setRules(t, f.space.ID, agentrules.Tasks, `{"changes_per_hour":2,"change":{"create":"yes"}}`)
	if got := f.decided(t, run, list); got.Decision != agentrules.DecidedYes {
		t.Fatalf("after a change = %q", got.Decision)
	}
	create := RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID}
	f.asRun(t, run, create)
	f.asRun(t, run, create)
	other := f.run(t, f.crew, "run_2", "")
	if got := f.decided(t, other, create); got.Decision != agentrules.DecidedLimit {
		t.Fatalf("the third change this hour = %q", got.Decision)
	}
	if got := f.decided(t, other, list); got.Decision != agentrules.DecidedYes {
		t.Fatalf("reading after the limit = %q", got.Decision)
	}
}

func TestARunReachesNoFurtherThanItsOwner(t *testing.T) {
	f := newRolesFixture(t, "run-reach")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	closed := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Closed")
	here := f.run(t, f.crew, "run_here", "", f.space.ID)
	child := f.run(t, f.crew, "run_child", here.ID, f.space.ID, other.ID)
	for name, test := range map[string]struct {
		run     *OwnerRun
		spaceID string
		want    error
	}{
		"a Space the run wasn't given":      {here, other.ID, ErrSpaceForbidden},
		"a Space its parent wasn't given":   {child, other.ID, ErrSpaceForbidden},
		"a Space its owner isn't in":        {f.run(t, f.crew, "run_all", ""), closed.ID, ErrSpaceForbidden},
		"a page that doesn't belong to any": {here, "", ErrOwnerSyncInvalid},
	} {
		if _, err := f.database.RunPagePermit(f.ctx, test.run, test.spaceID, agentrules.Tasks); !errors.Is(err, test.want) {
			t.Errorf("%s: RunPagePermit() = %v, want %v", name, err, test.want)
		}
		if _, err := f.database.AllowRun(f.ctx, test.run, RunRequest{Tool: "teams.task_list", SpaceID: test.spaceID}); !errors.Is(err, test.want) {
			t.Errorf("%s: AllowRun() = %v, want %v", name, err, test.want)
		}
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RunPagePermit(f.ctx, here, f.space.ID, agentrules.Tasks); err == nil {
		t.Error("the run of someone who left still reads the Space")
	}
}

func TestStoppingOneRunStopsItsFamily(t *testing.T) {
	f := newRolesFixture(t, "run-stop")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	start := func(id, parentID, deviceID string) (*StartedRun, error) {
		return f.database.StartRun(f.ctx, f.crew.ID, StartRunInput{ID: id, Kind: "agent", SessionID: "chat", ParentRunID: parentID, DeviceID: deviceID, Given: permit.Open()})
	}
	passes := map[string]string{}
	for _, run := range []struct{ id, parent string }{{"run_1", ""}, {"run_2", "run_1"}, {"run_3", "run_2"}, {"run_other", ""}} {
		started, err := start(run.id, run.parent, memoryDevice)
		if err != nil {
			t.Fatal(err)
		}
		passes[run.id] = started.Pass.Token
	}
	if _, err := start("run_4", "run_3", memoryDevice); !errors.Is(err, ErrRunTooDeep) {
		t.Fatalf("a fourth level = %v", err)
	}
	if _, err := f.database.UpdateRun(f.ctx, f.crew.ID, "run_1", otherDevice, RunPatch{State: "done"}); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("another computer ended a run: %v", err)
	}
	if err := f.database.StopRun(f.ctx, f.rest.ID, "run_1"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("someone else stopped a run: %v", err)
	}
	if err := f.database.StopRun(f.ctx, f.crew.ID, "run_3"); err != nil {
		t.Fatal(err)
	}
	for id, token := range passes {
		_, err := f.database.VerifyRunPass(f.ctx, token)
		if works := id == "run_other"; (err == nil) != works {
			t.Errorf("the pass of %s after the stop = %v", id, err)
		}
	}
	if _, err := start("run_5", "run_1", memoryDevice); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("a stopped family grew: %v", err)
	}
	if _, err := f.database.RenewRunPass(f.ctx, f.crew.ID, "run_2", memoryDevice); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("a stopped run got a pass: %v", err)
	}
	runs, err := f.database.OwnerRuns(f.ctx, f.crew.ID, true)
	if err != nil || len(runs) != 1 || runs[0].ID != "run_other" {
		t.Fatalf("what still runs = %+v, %v", runs, err)
	}
	if _, err := f.database.Conn.Exec(`UPDATE account_devices SET revoked_at=now() WHERE user_id=$1 AND device_id=$2`, f.crew.ID, memoryDevice); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.VerifyRunPass(f.ctx, passes["run_other"]); !errors.Is(err, ErrRunPassInvalid) {
		t.Fatalf("a revoked computer's pass = %v", err)
	}
}
