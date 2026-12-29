package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

// found writes down that a run read a private channel of a Space.
func (f rolesFixture) found(t *testing.T, run *OwnerRun, space *Space) {
	t.Helper()
	f.exec(t, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private) VALUES($1,$2,'social',$3,true)`,
		run.RootRunID, space.ID, "channel:secret_"+space.ID)
}

func (f rolesFixture) spacesReadBy(t *testing.T, run *OwnerRun) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM owner_run_sources WHERE root_run_id=$1 AND space_id<>'' AND private`, run.RootRunID)
}

func TestAChatThatReadAnotherSpaceStaysShut(t *testing.T) {
	f := newRolesFixture(t, "work-chats")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	f.chat(t, f.crew, "chat_here", "Here", "What's new?", "Nothing")
	f.chat(t, f.crew, "chat_there", "There", "What's the plan there?", "They drop the old plan")
	reader := func(id, chat string, read *Space) *OwnerRun {
		t.Helper()
		run := f.run(t, f.crew, id, "")
		f.exec(t, `UPDATE owner_runs SET session_id=$2 WHERE id=$1`, id, chat)
		f.found(t, run, read)
		return run
	}
	reader("run_here", "chat_here", f.space)
	own := reader("run_there", "chat_there", other)

	limited, free := f.run(t, f.crew, "run_one", "", f.space.ID), f.run(t, f.crew, "run_all", "")
	listed := func(run *OwnerRun) []string {
		t.Helper()
		ctx := f.ctx
		if run != nil {
			ctx = f.inside(run)
		}
		chats, err := f.database.ListOwnerAgentSessions(ctx, f.crew.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, chat := range chats {
			ids = append(ids, chat.ID)
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{"chat_here", "chat_there"}
	if got := listed(limited); !slices.Equal(got, both[:1]) {
		t.Errorf("a run of one Space lists %v", got)
	}
	if got := listed(free); !slices.Equal(got, both) {
		t.Errorf("a run of every Space lists %v", got)
	}
	if got := listed(nil); !slices.Equal(got, both) {
		t.Errorf("the person lists %v", got)
	}
	if _, err := f.database.ListOwnerAgentTurns(f.inside(limited), f.crew.ID, "chat_there", ""); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Errorf("a run of one Space opens the other's chat: %v", err)
	}
	if _, err := f.database.ListOwnerAgentTurnChanges(f.inside(limited), f.crew.ID, "chat_there", 0); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Errorf("a run of one Space follows the other's chat: %v", err)
	}
	if page, err := f.database.ListOwnerAgentTurns(f.inside(limited), f.crew.ID, "chat_here", ""); err != nil || len(page.Turns) != 1 {
		t.Errorf("a run opens a chat of its own Space = %+v, %v", page, err)
	}
	// What it may open counts as read, with the place it was in.
	if got := f.spacesReadBy(t, limited); got != 1 {
		t.Errorf("a run that opened a chat read %d private places", got)
	}
	if page, err := f.database.ListOwnerAgentTurns(f.inside(free), f.crew.ID, "chat_there", ""); err != nil || len(page.Turns) != 1 {
		t.Errorf("a run of every Space opens it = %+v, %v", page, err)
	}
	if got := f.count(t, `SELECT count(*) FROM owner_run_sources WHERE root_run_id=$1 AND space_id=$2 AND private`, free.RootRunID, other.ID); got != 1 {
		t.Errorf("a run of every Space carries %d places of the chat it opened", got)
	}
	// A run always sees its own work, whatever it was limited to since.
	f.exec(t, `UPDATE owner_runs SET space_ids=ARRAY[$2] WHERE id=$1`, own.ID, f.space.ID)
	if page, err := f.database.ListOwnerAgentTurns(f.inside(f.runNow(t, f.crew, own.ID)), f.crew.ID, "chat_there", ""); err != nil || len(page.Turns) != 1 {
		t.Errorf("a run opens its own chat = %+v, %v", page, err)
	}
}

func TestAJobThatReadAnotherSpaceStaysShut(t *testing.T) {
	f := newRolesFixture(t, "work-jobs")
	asker, helper := f.twoBots(t)
	other := f.secondSpace(t, "Elsewhere")
	f.exec(t, `UPDATE owner_bots SET default_device_id=$2 WHERE id=$1`, helper, memoryDevice)
	for id, space := range map[string]*Space{"job_here": f.space, "job_there": other} {
		f.botJob(t, f.crew, helper, id, nil)
		f.found(t, f.botRun(t, f.crew, helper, id, nil), space)
	}
	f.exec(t, `INSERT INTO owner_bot_exchanges(id,owner_user_id,kind,from_bot_id,to_bot_id,to_job_id,device_id,prompt,response,state,effective_mode,expires_at)
		SELECT 'bex_'||j,$1,'delegate',$2,$3,j,$4,'Look','I looked','completed','ask',now()+interval '1 day' FROM unnest(ARRAY['job_here','job_there']) AS j`,
		f.crew.ID, asker, helper, memoryDevice)

	limited, free := f.run(t, f.crew, "run_one", "", f.space.ID), f.run(t, f.crew, "run_all", "")
	for _, reader := range []struct {
		run  *OwnerRun
		want int
	}{{limited, 1}, {free, 2}} {
		ctx := f.inside(reader.run)
		if jobs, err := f.database.ListBotJobsByBot(ctx, f.crew.ID, helper, 0); err != nil || len(jobs) != reader.want {
			t.Errorf("%s lists %d jobs, %v", reader.run.ID, len(jobs), err)
		}
		if exchanges, err := f.database.ListBotExchanges(ctx, f.crew.ID, "", 0); err != nil || len(exchanges) != reader.want {
			t.Errorf("%s lists %d exchanges, %v", reader.run.ID, len(exchanges), err)
		}
		if got := f.spacesReadBy(t, reader.run); got != reader.want {
			t.Errorf("%s read %d private places", reader.run.ID, got)
		}
	}
	if _, err := f.database.GetBotJob(f.inside(limited), f.crew.ID, "job_there"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Errorf("a run of one Space opens the other's job: %v", err)
	}
	if _, err := f.database.GetBotExchange(f.inside(limited), f.crew.ID, "bex_job_there"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Errorf("a run of one Space opens the other's exchange: %v", err)
	}
	if job, err := f.database.GetBotJob(f.inside(limited), f.crew.ID, "job_here"); err != nil || job.ID != "job_here" {
		t.Errorf("a run opens a job of its own Space = %+v, %v", job, err)
	}
	if jobs, err := f.database.ListBotJobsByBot(f.ctx, f.crew.ID, helper, 0); err != nil || len(jobs) != 2 {
		t.Errorf("the person lists %d jobs, %v", len(jobs), err)
	}
}

func TestAGroupLeavesOutWhatWasFoundElsewhere(t *testing.T) {
	f := newRolesFixture(t, "work-groups")
	asker, helper := f.twoBots(t)
	other := f.secondSpace(t, "Elsewhere")
	group, err := f.database.CreateBotGroup(f.ctx, f.crew.ID, CreateBotGroupInput{Name: "Crew", BotIDs: []string{asker, helper}})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE owner_bots SET default_device_id=$2 WHERE id=$1`, helper, memoryDevice)
	for bot, space := range map[string]*Space{asker: f.space, helper: other} {
		talk, err := f.database.BotGroupConversation(f.ctx, f.crew.ID, group.ID, bot, "talk_"+bot)
		if err != nil {
			t.Fatal(err)
		}
		f.botJob(t, f.crew, bot, "job_"+bot, func(in *CreateBotJobInput) { in.SessionID = talk.ID })
		f.found(t, f.botRun(t, f.crew, bot, "job_"+bot, func(in *StartRunInput) { in.SessionID = talk.ID }), space)
		if _, err := f.database.PostBotGroupMessage(f.ctx, f.crew.ID, group.ID, PostBotGroupMessageInput{SenderKind: "bot", SenderBotID: bot, Body: "I looked"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.database.PostBotGroupMessage(f.ctx, f.crew.ID, group.ID, PostBotGroupMessageInput{SenderKind: "owner", Body: "Look around"}); err != nil {
		t.Fatal(err)
	}
	limited, free := f.run(t, f.crew, "run_one", "", f.space.ID), f.run(t, f.crew, "run_all", "")
	for run, want := range map[*OwnerRun]int{limited: 2, free: 3} {
		said, err := f.database.ListBotGroupMessages(f.inside(run), f.crew.ID, group.ID, 0)
		if err != nil || len(said) != want {
			t.Errorf("%s reads %d messages, want %d, %v", run.ID, len(said), want, err)
		}
		if run == limited && slices.ContainsFunc(said, func(m OwnerBotGroupMessage) bool { return m.SenderBotID == helper }) {
			t.Error("a run of one Space reads what a Bot found in the other")
		}
	}
}

// A yes may add a Space to a job. The question then names it with the name the server knows, whatever the agent wrote.
func TestAQuestionNamesTheSpacesItsYesAdds(t *testing.T) {
	f := newRolesFixture(t, "work-names")
	f.confirmDevice(t, f.crew, memoryDevice)
	other := f.secondSpace(t, "Elsewhere")
	hers := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Not theirs")
	run := f.run(t, f.crew, "run_1", "", f.space.ID)
	asks := func(details string) (map[string]any, error) {
		t.Helper()
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: run.ID, Action: "x", Summary: "Read your calendar?",
			DetailsJSON: json.RawMessage(details), TTL: time.Hour})
		if err != nil {
			return nil, err
		}
		said := map[string]any{}
		if err := json.Unmarshal(question.DetailsJSON, &said); err != nil {
			t.Fatal(err)
		}
		return said, nil
	}
	said, err := asks(fmt.Sprintf(`{"command":"ls <x>","also_works_in":"nowhere","add":{"spaces":[%q,%q],"projects":["/a"]}}`, other.ID, f.space.ID))
	if err != nil || said["also_works_in"] != "Elsewhere, "+f.space.Name || said["command"] != "ls <x>" || said["add"] == nil {
		t.Fatalf("details = %v, %v", said, err)
	}
	if said, err := asks(`{"also_works_in":"nowhere","add":{"projects":["/a"]}}`); err != nil || said["also_works_in"] != nil {
		t.Fatalf("a question that adds no Space = %v, %v", said, err)
	}
	if _, err := asks(fmt.Sprintf(`{"add":{"spaces":[%q]}}`, hers.ID)); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("a Space its owner isn't in = %v", err)
	}
	if _, err := asks(`{"add":{"spaces":"all"}}`); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("a list that is none = %v", err)
	}
}

func TestAJobWaitsUntilEveryQuestionIsAnswered(t *testing.T) {
	f := newRolesFixture(t, "work-waits")
	device := f.signingDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_waits")
	f.botJob(t, f.crew, "bot_waits", "job_1", func(in *CreateBotJobInput) { in.State = "running" })
	f.botRun(t, f.crew, "bot_waits", "job_1", nil)
	asks := func() string {
		t.Helper()
		question, err := f.database.CreateBotQuestion(f.ctx, f.crew.ID, CreateBotQuestionInput{RunID: "job_1", Action: "x", Summary: "May I?", TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return question.ID
	}
	state := func() string {
		t.Helper()
		job, err := f.database.GetBotJob(f.ctx, f.crew.ID, "job_1")
		if err != nil {
			t.Fatal(err)
		}
		return job.State
	}
	first, second := asks(), asks()
	f.answer(t, f.crew, device, first, "allowed_once")
	if got := state(); got != "waiting" {
		t.Fatalf("with one question open the job is %s", got)
	}
	f.answer(t, f.crew, device, second, "refused")
	if got := state(); got != "running" {
		t.Fatalf("with no question open the job is %s", got)
	}
}

// Nobody can take back what a computer is doing. Telling a Bot something at once counts on hearing that.
func TestAMessageThatIsBeingDoneStays(t *testing.T) {
	f := newRolesFixture(t, "work-taken")
	f.confirmDevice(t, f.crew, memoryDevice)
	sess := boundSession(f.crew.ID, "taken_sid", "taken_ref")
	sess.DeviceID = memoryDevice
	if err := f.database.CreateBoundSession(f.ctx, sess, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	f.bot(t, f.crew, "bot_taken")
	id := queueID(1)
	if err := f.tellBot(f.crew, id, "bot_taken", "bot_taken_first", memoryDevice, "Tidy up", true); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, memoryDevice, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.database.CancelQueuedMessage(f.ctx, f.crew.ID, id); !errors.Is(err, ErrQueueTaken) {
		t.Fatalf("taking it back = %v", err)
	}
	if _, err := f.database.WithdrawQueuedMessage(f.ctx, f.crew.ID, id); !errors.Is(err, ErrQueueTaken) {
		t.Fatalf("withdrawing it = %v", err)
	}
	if err := f.database.HeartbeatQueuedMessage(f.ctx, f.crew.ID, id, memoryDevice); err != nil {
		t.Fatal(err)
	}
	if err := f.database.HeartbeatQueuedMessage(f.ctx, f.crew.ID, id, otherDevice); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("another computer's sign of life = %v", err)
	}
}

// A Bot says how its automation went. That never touches another Bot's job.
func TestAnAutomationOnlyQuietsItsOwnJob(t *testing.T) {
	f := newRolesFixture(t, "work-quiet")
	asker, helper := f.twoBots(t)
	f.exec(t, `UPDATE owner_bots SET default_device_id=$2 WHERE id=$1`, helper, memoryDevice)
	f.botJob(t, f.crew, helper, "job_theirs", nil)
	f.botRun(t, f.crew, helper, "job_theirs", nil)
	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_theirs", CompleteBotJobInput{State: "failed"}); err != nil {
		t.Fatal(err)
	}
	f.automation(t, asker, "auto_quiet", nil)
	f.botJob(t, f.crew, asker, "job_mine", nil)
	mine := f.botRun(t, f.crew, asker, "job_mine", nil)
	quiet := func(minute int, jobID string, asRun bool) string {
		t.Helper()
		claimed, err := f.database.ClaimAutomationRun(f.ctx, f.crew.ID, "auto_quiet", memoryDevice, time.Now().UTC().Truncate(time.Minute).Add(time.Duration(minute)*time.Minute), 0)
		if err != nil {
			t.Fatal(err)
		}
		ctx := f.ctx
		if asRun {
			ctx = f.inside(mine)
		}
		outcome, err := f.database.RecordAutomationRunResult(ctx, f.crew.ID, claimed.ID, AutomationRunResultInput{State: "quiet", JobID: jobID})
		if err != nil {
			t.Fatal(err)
		}
		return outcome.Run.JobID
	}
	if got := quiet(0, "job_theirs", true); got != "job_mine" {
		t.Errorf("a run's pass writes down the job %q", got)
	}
	quiet(1, "job_theirs", false)
	if seen := f.count(t, `SELECT count(*) FROM owner_bot_jobs WHERE id='job_theirs' AND seen_at IS NOT NULL`); seen != 0 {
		t.Error("another Bot's failed job was put away unread")
	}
	if seen := f.count(t, `SELECT count(*) FROM owner_bot_jobs WHERE id='job_mine' AND seen_at IS NOT NULL`); seen != 1 {
		t.Error("a quiet automation's own job still asks to be read")
	}
}
