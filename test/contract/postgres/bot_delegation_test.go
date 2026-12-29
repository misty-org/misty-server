package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

// twoBots makes a Bot that asks and one that answers, the second on the other computer.
func (f rolesFixture) twoBots(t *testing.T) (asker, helper string) {
	t.Helper()
	f.confirmDevice(t, f.crew, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	sess := boundSession(f.crew.ID, "two_bots_"+f.crew.ID, "two_bots_ref_"+f.crew.ID)
	sess.DeviceID = memoryDevice
	if err := f.database.CreateBoundSession(f.ctx, sess, SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	asker, helper = "bot_asker_"+f.crew.ID, "bot_helper_"+f.crew.ID
	f.bot(t, f.crew, asker)
	f.bot(t, f.crew, helper)
	f.exec(t, `UPDATE owner_bots SET default_device_id=$2 WHERE id=$1`, helper, otherDevice)
	return asker, helper
}

func (f rolesFixture) exchange(t *testing.T, asker, helper, id, fromJobID string) *OwnerBotExchange {
	t.Helper()
	exchange, err := f.database.CreateBotExchange(f.ctx, f.crew.ID, CreateBotExchangeInput{ID: id, Kind: "delegate", FromBotID: asker, ToBotID: helper, FromJobID: fromJobID, DeviceID: memoryDevice, Prompt: "Look"})
	if err != nil {
		t.Fatalf("CreateBotExchange(%s) = %v", id, err)
	}
	return exchange
}

func (f rolesFixture) delegate(id, asker, helper, exchangeID string) error {
	args, _ := json.Marshal(map[string]string{"session": "talk_queued_" + id, "bot_id": helper, "exchange_id": exchangeID, "text": "Look"})
	return f.database.QueueMessage(f.ctx, f.crew.ID, QueuedMessage{ID: id, SessionID: "talk_queued_" + id, BotID: helper, TargetDeviceID: otherDevice,
		FromDeviceID: memoryDevice, FromJKT: testkit.TestThumbprint, Op: OpBotDelegate, Args: string(args), Proof: "proof", OriginKind: "bot", OriginBotID: asker}, nil)
}

func (f rolesFixture) exchangeState(t *testing.T, id string) string {
	t.Helper()
	exchange, err := f.database.GetBotExchange(f.ctx, f.crew.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return exchange.State
}

func TestWorkOneBotGivesAnotherStaysInTheFamily(t *testing.T) {
	f := newRolesFixture(t, "bot-gives")
	asker, helper := f.twoBots(t)
	other := f.secondSpace(t, "Elsewhere")
	f.botJob(t, f.crew, asker, "job_ask", nil)
	parent := f.botRun(t, f.crew, asker, "job_ask", func(in *StartRunInput) {
		in.SpaceIDs, in.MinutesLimit, in.CentsLimit = []string{f.space.ID}, 30, 200
	})
	helps := func(id, exchangeID string, job func(*CreateBotJobInput), change func(*StartRunInput)) (*OwnerRun, error) {
		t.Helper()
		f.botJob(t, f.crew, helper, id, func(in *CreateBotJobInput) {
			in.DeviceID = otherDevice
			if job != nil {
				job(in)
			}
		})
		return f.startBot(f.crew, helper, id, func(in *StartRunInput) {
			in.DeviceID, in.ExchangeID = otherDevice, exchangeID
			if change != nil {
				change(in)
			}
		})
	}
	under := func(run *OwnerRun, err error) {
		t.Helper()
		if err != nil || run.RootRunID != parent.ID || run.ParentRunID != parent.ID || run.Depth != 1 || run.MinutesLimit != 30 || run.CentsLimit != 200 ||
			!slices.Equal(run.SpaceIDs, []string{f.space.ID}) {
			t.Fatalf("the helper's run = %+v, %v", run, err)
		}
	}

	f.exchange(t, asker, helper, "ex_named", "job_ask")
	under(helps("job_named", "ex_named", nil, func(in *StartRunInput) { in.SpaceIDs = []string{f.space.ID, other.ID} }))
	if f.exchangeState(t, "ex_named") != "running" {
		t.Fatal("the exchange doesn't say that its Bot works on it")
	}

	// The host leaves the exchange out. The job was made from its message, so it is still found.
	f.exchange(t, asker, helper, "ex_queued", "job_ask")
	if err := f.delegate(queueID(1), asker, helper, "ex_queued"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, otherDevice, queueID(1)); err != nil {
		t.Fatal(err)
	}
	under(helps("queued_"+queueID(1), "", nil, nil))
	// The same goes for one whose exchange was told the job, and for a job that only names the one above it.
	f.exchange(t, asker, helper, "ex_told", "job_ask")
	jobID := "job_told"
	if _, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, "ex_told", UpdateBotExchangeInput{State: "running", ToJobID: &jobID}); err != nil {
		t.Fatal(err)
	}
	under(helps(jobID, "", nil, nil))
	under(helps("job_under", "", func(in *CreateBotJobInput) { in.ParentJobID = "job_ask" }, nil))

	// What the asker read, the helper carries. What it asks for is refused where it doesn't belong.
	f.readRules(t, parent, f.space.ID, agentrules.Tasks)
	f.asRun(t, parent, RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID, OutsideText: true})
	if n := f.count(t, `SELECT count(*) FROM owner_run_sources WHERE root_run_id=$1`, f.runNow(t, f.crew, "job_named").RootRunID); n == 0 {
		t.Fatal("the helper forgot what the asker read")
	}
	f.exchange(t, asker, helper, "ex_back", "job_ask")
	f.botJob(t, f.crew, asker, "job_wrong", nil)
	if _, err := f.startBot(f.crew, asker, "job_wrong", func(in *StartRunInput) { in.ExchangeID = "ex_back" }); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("another Bot takes the exchange = %v", err)
	}
	if _, err := helps("job_unknown", "ex_nowhere", nil, nil); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("an unknown exchange = %v", err)
	}
	if _, err := helps("job_second", "ex_named", nil, nil); !errors.Is(err, ErrOwnerSyncConflict) {
		t.Fatalf("a second job for one exchange = %v", err)
	}

	// Two levels at most, also through Bots: the helper's helper is the last.
	f.exchange(t, helper, asker, "ex_deep", "job_named")
	f.botJob(t, f.crew, asker, "job_deep", nil)
	deep := f.botRun(t, f.crew, asker, "job_deep", func(in *StartRunInput) { in.ExchangeID = "ex_deep" })
	if deep.Depth != 2 || deep.RootRunID != parent.ID {
		t.Fatalf("the helper's helper = %+v", deep)
	}
	if _, err := f.database.CreateBotExchange(f.ctx, f.crew.ID, CreateBotExchangeInput{Kind: "delegate", FromBotID: asker, ToBotID: helper, FromJobID: "job_deep", Prompt: "Look"}); !errors.Is(err, ErrBotDelegationDepth) {
		t.Fatalf("a third level = %v", err)
	}

	// One Stop ends them all, and what still waited is gone.
	if err := f.delegate(queueID(2), asker, helper, "ex_back"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.StopRun(f.ctx, f.crew.ID, parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"job_ask", "job_named", "queued_" + queueID(1), "job_told", "job_under", "job_deep"} {
		if run := f.runNow(t, f.crew, id); run.State != "stopped" {
			t.Errorf("%s after the Stop = %s", id, run.State)
		}
	}
	for _, id := range []string{"ex_named", "ex_queued", "ex_told", "ex_back", "ex_deep"} {
		if state := f.exchangeState(t, id); state != "canceled" {
			t.Errorf("%s after the Stop = %s", id, state)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM owner_queued_messages WHERE owner_user_id=$1 AND state='waiting'`, f.crew.ID); n != 0 {
		t.Fatalf("%d messages still wait after the Stop", n)
	}
	if _, err := f.database.CreateBotExchange(f.ctx, f.crew.ID, CreateBotExchangeInput{Kind: "delegate", FromBotID: asker, ToBotID: helper, FromJobID: "job_ask", Prompt: "Look"}); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("a stopped Bot asks another = %v", err)
	}
}

func TestADelegationThatIsOverNeverStarts(t *testing.T) {
	f := newRolesFixture(t, "bot-over")
	asker, helper := f.twoBots(t)
	f.botJob(t, f.crew, asker, "job_ask", nil)
	f.botRun(t, f.crew, asker, "job_ask", nil)

	// Calling the exchange off takes its message back in the same step.
	f.exchange(t, asker, helper, "ex_off", "job_ask")
	if err := f.delegate(queueID(1), asker, helper, "ex_off"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, "ex_off", UpdateBotExchangeInput{State: "canceled"}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, otherDevice, queueID(1)); err == nil {
		t.Fatal("a computer took a message whose exchange was called off")
	}
	if n := f.count(t, `SELECT count(*) FROM owner_queued_messages WHERE owner_user_id=$1`, f.crew.ID); n != 0 {
		t.Fatalf("%d messages still wait", n)
	}
	if err := f.delegate(queueID(2), asker, helper, "ex_off"); !errors.Is(err, ErrExchangeNotOpen) {
		t.Fatalf("sending one for a closed exchange = %v", err)
	}
	if err := f.delegate(queueID(3), asker, helper, "ex_nowhere"); !errors.Is(err, ErrOwnerSyncNotFound) {
		t.Fatalf("sending one without an exchange = %v", err)
	}
	f.botJob(t, f.crew, helper, "job_late", func(in *CreateBotJobInput) { in.DeviceID = otherDevice })
	if _, err := f.startBot(f.crew, helper, "job_late", func(in *StartRunInput) { in.DeviceID, in.ExchangeID = otherDevice, "ex_off" }); !errors.Is(err, ErrExchangeNotOpen) {
		t.Fatalf("starting on a closed exchange = %v", err)
	}

	// One that ran out while its computer was away is refused by the queue, and the tidy job ends it.
	f.exchange(t, asker, helper, "ex_old", "job_ask")
	if err := f.delegate(queueID(4), asker, helper, "ex_old"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE owner_bot_exchanges SET expires_at=now()-interval '1 minute' WHERE id='ex_old'`)
	if err := f.database.TakeQueuedMessage(f.ctx, f.crew.ID, otherDevice, queueID(4)); !errors.Is(err, ErrExchangeNotOpen) {
		t.Fatalf("taking one that ran out = %v", err)
	}
	if _, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, "ex_old", UpdateBotExchangeInput{State: "running"}); !errors.Is(err, ErrExchangeNotOpen) || f.exchangeState(t, "ex_old") != "expired" {
		t.Fatalf("starting on one that ran out = %v, %s", err, f.exchangeState(t, "ex_old"))
	}

	f.exchange(t, asker, helper, "ex_tidy", "job_ask")
	if err := f.delegate(queueID(5), asker, helper, "ex_tidy"); err != nil {
		t.Fatal(err)
	}
	f.exchange(t, asker, helper, "ex_busy", "job_ask")
	f.botJob(t, f.crew, helper, "job_busy", func(in *CreateBotJobInput) { in.DeviceID = otherDevice })
	if _, err := f.startBot(f.crew, helper, "job_busy", func(in *StartRunInput) { in.DeviceID, in.ExchangeID = otherDevice, "ex_busy" }); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE owner_bot_exchanges SET expires_at=now()-interval '1 minute' WHERE id IN ('ex_tidy','ex_busy')`)
	if _, err := f.database.ExpireBotExchanges(f.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if f.exchangeState(t, "ex_tidy") != "expired" || f.exchangeState(t, "ex_busy") != "running" {
		t.Fatalf("after the tidy job = %s and %s", f.exchangeState(t, "ex_tidy"), f.exchangeState(t, "ex_busy"))
	}
	if n := f.count(t, `SELECT count(*) FROM owner_queued_messages WHERE owner_user_id=$1`, f.crew.ID); n != 0 {
		t.Fatalf("%d messages still wait after the tidy job", n)
	}
	// Once the job behind it is over, that one runs out too.
	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_busy", CompleteBotJobInput{State: "failed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.ExpireBotExchanges(f.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if state := f.exchangeState(t, "ex_busy"); state != "expired" {
		t.Fatalf("after its job ended = %s", state)
	}
}

func TestAnExchangeOnlyMovesForward(t *testing.T) {
	f := newRolesFixture(t, "bot-steps")
	asker, helper := f.twoBots(t)
	move := func(id, state string) error {
		_, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, id, UpdateBotExchangeInput{State: state})
		return err
	}
	for _, end := range []string{"completed", "refused", "expired", "canceled"} {
		id := "ex_" + end
		f.exchange(t, asker, helper, id, "")
		if err := move(id, "running"); err != nil {
			t.Fatal(err)
		}
		if err := move(id, "queued"); !errors.Is(err, ErrOwnerSyncConflict) {
			t.Fatalf("back from running to queued = %v", err)
		}
		said := "First"
		if _, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, id, UpdateBotExchangeInput{State: end, Response: &said}); err != nil {
			t.Fatal(err)
		}
		for _, next := range []string{"queued", "running", "completed", "refused", "expired", "canceled"} {
			if err := move(id, next); (next == end) != (err == nil) || (err != nil && !errors.Is(err, ErrExchangeNotOpen)) {
				t.Errorf("from %s to %s = %v", end, next, err)
			}
		}
		later := "Second"
		if got, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, id, UpdateBotExchangeInput{State: end, Response: &later}); err != nil || got.Response != "First" {
			t.Errorf("a second answer = %+v, %v", got, err)
		}
	}
	if err := move("ex_completed", "nonsense"); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("an unknown state = %v", err)
	}

	long, err := f.database.CreateBotExchange(f.ctx, f.crew.ID, CreateBotExchangeInput{ID: "ex_long", Kind: "ask", FromBotID: asker, ToBotID: helper, Prompt: "Look", TTL: 90 * 24 * time.Hour, State: "pending_approval"})
	if err != nil || time.Until(long.ExpiresAt) > 24*time.Hour+time.Minute || time.Until(long.ExpiresAt) < 23*time.Hour {
		t.Fatalf("the longest wait = %+v, %v", long, err)
	}
	// What waits for its owner's yes, a run can only call off.
	byRun := func(state string) error {
		_, err := f.database.UpdateBotExchange(context.WithoutCancel(f.ctx), f.crew.ID, "ex_long", UpdateBotExchangeInput{State: state, ByRun: true})
		return err
	}
	if err := byRun("queued"); !errors.Is(err, ErrOwnerSyncForbidden) {
		t.Fatalf("a run approves for its owner = %v", err)
	}
	if err := byRun("canceled"); err != nil {
		t.Fatalf("a run calls it off = %v", err)
	}
}

func TestABotOnlyWorksOnItsComputer(t *testing.T) {
	f := newRolesFixture(t, "bot-place")
	asker, helper := f.twoBots(t)
	if _, err := f.database.CreateBotJob(f.ctx, f.crew.ID, CreateBotJobInput{ID: "job_1", BotID: helper, SessionID: "talk_1", DeviceID: memoryDevice}); !errors.Is(err, ErrWrongComputer) {
		t.Fatalf("a job on another computer = %v", err)
	}
	if _, err := f.database.CreateBotAutomation(f.ctx, f.crew.ID, CreateBotAutomationInput{BotID: helper, DeviceID: memoryDevice, Name: "Mornings", CronExpr: "0 9 * * *", Timezone: "UTC", Prompt: "Look"}); !errors.Is(err, ErrWrongComputer) {
		t.Fatalf("an automation on another computer = %v", err)
	}
	f.botJob(t, f.crew, asker, "job_2", nil)
	f.exec(t, `UPDATE account_devices SET confirmed_at=NULL WHERE user_id=$1 AND device_id=$2`, f.crew.ID, memoryDevice)
	if _, err := f.database.IssueRunPass(f.ctx, f.crew.ID, IssueRunPassInput{BotID: asker, JobID: "job_2", DeviceID: memoryDevice}); !errors.Is(err, ErrDeviceNotConfirmed) {
		t.Fatalf("a pass on the older route for a computer nobody confirmed = %v", err)
	}
}

// What a job has read, it can't unread: the marks and the list only ever grow, whatever a later report says.
func TestWhatAJobReadIsNeverTakenBack(t *testing.T) {
	f := newRolesFixture(t, "job-read")
	asker, helper := f.twoBots(t)
	yes, no := true, false
	marks := func(what string, private, outside bool, sources json.RawMessage, wantPrivate, wantOutside bool, want ...string) {
		t.Helper()
		var labels []string
		if err := json.Unmarshal(sources, &labels); err != nil || private != wantPrivate || outside != wantOutside || !slices.Equal(labels, want) {
			t.Fatalf("%s: private %v, outside %v, sources %s, %v; want %v, %v, %q", what, private, outside, sources, err, wantPrivate, wantOutside, want)
		}
	}
	job := func(what string, saved *OwnerBotJob, err error, private, outside bool, want ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s = %v", what, err)
		}
		marks(what, saved.TaintPrivate, saved.TaintOutside, saved.TaintSources, private, outside, want...)
	}

	f.botJob(t, f.crew, asker, "job_grows", nil)
	saved, err := f.database.UpdateBotJobProgress(f.ctx, f.crew.ID, "job_grows", UpdateBotJobProgressInput{TaintOutside: &yes, TaintSources: json.RawMessage(`["web"]`)})
	job("the first step", saved, err, false, true, "web")
	saved, err = f.database.UpdateBotJobProgress(f.ctx, f.crew.ID, "job_grows", UpdateBotJobProgressInput{TaintOutside: &no, TaintPrivate: &yes, TaintSources: json.RawMessage(`["library.read","web"]`)})
	job("a later step", saved, err, true, true, "web", "library.read")
	saved, err = f.database.UpdateBotJobProgress(f.ctx, f.crew.ID, "job_grows", UpdateBotJobProgressInput{TaintPrivate: &no, TaintSources: json.RawMessage(`[]`)})
	job("a step that read nothing", saved, err, true, true, "web", "library.read")
	saved, err = f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_grows", CompleteBotJobInput{State: "completed", TaintSources: json.RawMessage(`["mail"]`)})
	job("an end that says nothing was read", saved, err, true, true, "web", "library.read", "mail")

	f.botJob(t, f.crew, asker, "job_told_late", nil)
	if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_told_late", CompleteBotJobInput{State: "completed", TaintSources: json.RawMessage(`{"web":true}`)}); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("sources that are no list = %v", err)
	}
	saved, err = f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, "job_told_late", CompleteBotJobInput{State: "completed", TaintOutside: true, TaintSources: json.RawMessage(`["web"]`)})
	job("an end that is the first to tell", saved, err, false, true, "web")

	f.exchange(t, asker, helper, "ex_grows", "")
	for _, step := range []UpdateBotExchangeInput{
		{TaintOutside: &yes, TaintSources: json.RawMessage(`["web"]`)},
		{TaintOutside: &no, TaintPrivate: &yes, TaintSources: json.RawMessage(`["library.read"]`)},
		{TaintPrivate: &no, TaintSources: json.RawMessage(`[]`)},
	} {
		if _, err := f.database.UpdateBotExchange(f.ctx, f.crew.ID, "ex_grows", step); err != nil {
			t.Fatal(err)
		}
	}
	exchange, err := f.database.GetBotExchange(f.ctx, f.crew.ID, "ex_grows")
	if err != nil {
		t.Fatal(err)
	}
	marks("an exchange", exchange.TaintPrivate, exchange.TaintOutside, exchange.TaintSources, true, true, "web", "library.read")
}

func TestMemoryDoesNotTrustAJobThatReadOutside(t *testing.T) {
	f := newRolesFixture(t, "job-memory")
	asker, _ := f.twoBots(t)
	for id, end := range map[string]CompleteBotJobInput{
		"job_own":      {TaintSources: json.RawMessage(`["local file"]`)},
		"job_outside":  {TaintOutside: true, TaintSources: json.RawMessage(`["web"]`)},
		"job_unmarked": {TaintSources: json.RawMessage(`["browser.read"]`)},
	} {
		end.State, end.ReportJSON = "completed", json.RawMessage(`{"done":"Looked at `+id+`"}`)
		f.botJob(t, f.crew, asker, id, nil)
		if _, err := f.database.CompleteBotJobWithReport(f.ctx, f.crew.ID, id, end); err != nil {
			t.Fatal(err)
		}
	}
	batch := batchFor(f.refresh(t, f.crew), "")
	if batch == nil || len(batch.Items) != 3 {
		t.Fatalf("the feed = %#v", batch)
	}
	for _, id := range []string{"job_own", "job_outside", "job_unmarked"} {
		f.learn(t, f.crew, "", "Learned from "+id, MemorySource{Kind: "job", PlaceID: id}, "")
	}
	graph, err := f.database.MemoryGraph(f.ctx, f.crew.ID, f.space.ID)
	if err != nil || len(graph.Facts) != 3 {
		t.Fatalf("the graph = %#v, %v", graph, err)
	}
	for _, fact := range graph.Facts {
		if fact.NeedsLook != (fact.Statement != "Learned from job_own") {
			t.Fatalf("%q needs a look: %v", fact.Statement, fact.NeedsLook)
		}
	}
}
