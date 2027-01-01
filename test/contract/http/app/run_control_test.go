package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

const (
	runMacID   = "dev_a1111111-1111-4111-8111-111111111111"
	runPhoneID = "dev_a2222222-2222-4222-8222-222222222222"
)

// ownRuns is one person with a computer, a phone, a Space and a Bot of their own.
type ownRuns struct {
	*testing.T
	server     *Server
	userID     string
	mac, phone testkit.BoundSession
	space      *db.Space
	bot        string
}

type runAnswer struct {
	Run struct {
		ID          string       `json:"id"`
		Given       permit.Given `json:"given"`
		State       string       `json:"state"`
		Stopped     *bool        `json:"stopped"`
		RootRunID   string       `json:"root_run_id"`
		ParentRunID string       `json:"parent_run_id"`
		Depth       int          `json:"depth"`
	} `json:"run"`
	Pass struct {
		Token string `json:"token"`
	} `json:"pass"`
}

func newOwnRuns(t *testing.T, server *Server, name string) *ownRuns {
	t.Helper()
	user, err := server.Database.CreateUserWithUsername(name+"_"+attackRun, attackEmail(name), "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	f := &ownRuns{T: t, server: server, userID: user.ID, bot: "bot_" + name}
	for _, id := range []string{runMacID, runPhoneID} {
		seedConfirmedDevice(t, server, user.ID, id)
	}
	f.mac, f.phone = testkit.NewDeviceSession(t, server.Database, user.ID, "Mac", runMacID), testkit.NewDeviceSession(t, server.Database, user.ID, "Phone", runPhoneID)
	f.exec(`UPDATE sessions SET device_confirmed_at=now() WHERE user_id=$1`, user.ID)
	if f.space, err = server.Database.TestingCreateSpace(t.Context(), user.ID, "Work"); err != nil {
		t.Fatal(err)
	}
	f.addBot(f.bot)
	return f
}

func (f *ownRuns) exec(query string, args ...any) {
	f.Helper()
	if _, err := f.server.Database.Conn.Exec(query, args...); err != nil {
		f.Fatal(err)
	}
}

func (f *ownRuns) addBot(id string) {
	f.Helper()
	f.exec(`INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,default_device_id,card_json)
		VALUES($1,'srv_test',$2,'Bot','thr_'||$1,$3,'{"allowed_spaces":["*"]}')`, id, f.userID, runMacID)
}

// ask sends a request from a device, or with a run's pass. It fails when the answer is another one, and reads it.
func (f *ownRuns) ask(from any, method, path string, body any, status int, out any, headers ...string) *httptest.ResponseRecorder {
	f.Helper()
	var answer *httptest.ResponseRecorder
	switch from := from.(type) {
	case testkit.BoundSession:
		answer = hostRequest(f.T, f.server, from, method, "/v1"+path, body)
	case string:
		sent := map[string]string{"Authorization": "Bearer " + from}
		for n := 0; n < len(headers); n += 2 {
			sent[headers[n]] = headers[n+1]
		}
		answer = (&attackClient{t: f.T, server: f.server, address: "198.51.100.78:4000"}).do(method, "/v1"+path, body, sent)
	}
	if answer.Code != status {
		f.Fatalf("%s %s = %d %s, want %d", method, path, answer.Code, answer.Body.String(), status)
	}
	if code, ok := out.(string); ok {
		if !strings.Contains(answer.Body.String(), `"code":"`+code+`"`) {
			f.Fatalf("%s %s = %s, want %s", method, path, answer.Body.String(), code)
		}
	} else if out != nil {
		if err := json.Unmarshal(answer.Body.Bytes(), out); err != nil {
			f.Fatal(err)
		}
	}
	return answer
}

// newRun is what a computer sends to start an agent that nothing holds back, with more or other fields.
func newRun(id string, more map[string]any) map[string]any {
	body := map[string]any{"id": id, "kind": "agent", "given": permit.Open()}
	maps.Copy(body, more)
	return body
}

func (f *ownRuns) start(id string, more map[string]any) *runAnswer {
	f.Helper()
	var started runAnswer
	f.ask(f.mac, http.MethodPost, "/me/runs", newRun(id, more), http.StatusCreated, &started)
	return &started
}

func (f *ownRuns) state(id string) string {
	f.Helper()
	var got runAnswer
	f.ask(f.mac, http.MethodGet, "/me/runs/"+id, nil, http.StatusOK, &got.Run)
	if got.Run.Stopped == nil {
		f.Fatalf("the run %s doesn't say whether it was stopped", id)
	}
	return fmt.Sprintf("%s %v", got.Run.State, *got.Run.Stopped)
}

func TestTheAppStartsFollowsAndStopsRuns(t *testing.T) {
	server := attackServer(t)
	f, other := newOwnRuns(t, server, "runs"), newOwnRuns(t, server, "others")
	defer f.exec(`DELETE FROM owner_runs WHERE owner_user_id=ANY(ARRAY[$1,$2])`, f.userID, other.userID)

	every, none := f.start("run_every", nil), f.start("run_none", map[string]any{"given": testkit.GivenIn([]string{})})
	if !every.Run.Given.Reach[permit.Space].Any || every.Run.RootRunID != "run_every" || every.Run.Depth != 0 || every.Pass.Token == "" {
		t.Fatalf("a run without Spaces named = %+v", every)
	}
	if reach := none.Run.Given.Reach[permit.Space]; reach.Any || len(reach.These) != 0 {
		t.Fatalf("a run of no Space = %+v", none)
	}
	var spaces struct {
		Spaces []json.RawMessage `json:"spaces"`
	}
	if f.ask(none.Pass.Token, http.MethodGet, "/spaces", nil, http.StatusOK, &spaces); len(spaces.Spaces) != 0 {
		t.Fatalf("a run of no Space sees %+v", spaces)
	}
	f.ask(none.Pass.Token, http.MethodGet, "/spaces/"+f.space.ID, nil, http.StatusForbidden, "run_pass_space_forbidden")
	child := f.start("run_child", map[string]any{"parent_run_id": "run_none"})
	if child.Run.ParentRunID != "run_none" || child.Run.RootRunID != "run_none" || child.Run.Depth != 1 || child.Run.Given.Reach[permit.Space].Any || len(child.Run.Given.Reach[permit.Space].These) != 0 {
		t.Fatalf("a run it starts = %+v", child)
	}
	f.start("run_grandchild", map[string]any{"parent_run_id": "run_child"})
	f.start("run_beside", map[string]any{"parent_run_id": "run_none"})
	f.ask(f.mac, http.MethodPost, "/me/runs", newRun("run_deep", map[string]any{"parent_run_id": "run_grandchild"}), http.StatusConflict, "too_deep")

	// Only this branch: what is above and beside it goes on.
	f.ask(f.phone, http.MethodPost, "/me/runs/run_child/stop", map[string]any{"only_branch": true}, http.StatusNoContent, nil)
	for id, want := range map[string]string{"run_none": "running false", "run_child": "stopped true", "run_grandchild": "stopped true", "run_beside": "running false"} {
		if got := f.state(id); got != want {
			t.Errorf("after stopping a branch %s is %s, want %s", id, got, want)
		}
	}
	// One that ended by itself keeps its state, and says that its family was stopped.
	f.ask(f.mac, http.MethodPatch, "/me/runs/run_beside", map[string]any{"state": "done"}, http.StatusOK, nil)
	f.ask(f.phone, http.MethodPost, "/me/runs/run_beside/stop", nil, http.StatusNoContent, nil)
	for id, want := range map[string]string{"run_none": "stopped true", "run_beside": "done true", "run_every": "running false"} {
		if got := f.state(id); got != want {
			t.Errorf("after stopping the family %s is %s, want %s", id, got, want)
		}
	}
	f.ask(none.Pass.Token, http.MethodGet, "/me/runs/document?page=tasks&space_id="+f.space.ID, nil, http.StatusUnauthorized, nil)

	// The next turn of a job goes on with its run, and not with one that was stopped.
	f.ask(f.mac, http.MethodPatch, "/me/runs/run_every", map[string]any{"state": "done"}, http.StatusOK, nil)
	if next := f.start("run_next", map[string]any{"continues_run_id": "run_every"}); next.Run.RootRunID != "run_every" || next.Run.ParentRunID != "" {
		t.Fatalf("the next turn = %+v", next)
	}
	for named, want := range map[string]struct {
		status int
		code   string
	}{"run_none": {http.StatusConflict, "run_stopped"}, "run_nowhere": {http.StatusNotFound, "not_found"}} {
		f.ask(f.mac, http.MethodPost, "/me/runs", newRun("run_refused", map[string]any{"continues_run_id": named}), want.status, want.code)
	}

	// A run without what it is given isn't started, and neither is one that says it in the words of an older app.
	f.ask(f.mac, http.MethodPost, "/me/runs", map[string]any{"id": "run_bare", "kind": "agent"}, http.StatusBadRequest, nil)
	f.ask(f.mac, http.MethodPost, "/me/runs", newRun("run_old", map[string]any{"space_ids": []string{}}), http.StatusBadRequest, nil)

	// Its person takes something back from their phone. Its own pass can't.
	next := f.start("run_kept", nil)
	f.ask(next.Pass.Token, http.MethodPost, "/me/runs/run_kept/narrow", testkit.GivenIn([]string{}), http.StatusForbidden, nil)
	f.ask(next.Pass.Token, http.MethodGet, "/spaces/"+f.space.ID, nil, http.StatusOK, nil)
	f.ask(f.phone, http.MethodPost, "/me/runs/run_kept/narrow", testkit.GivenIn([]string{}), http.StatusOK, nil)
	f.ask(next.Pass.Token, http.MethodGet, "/spaces/"+f.space.ID, nil, http.StatusForbidden, "run_pass_space_forbidden")

	// Another person's run isn't there, for looking, stopping, narrowing or going on with.
	f.ask(other.mac, http.MethodGet, "/me/runs/run_every", nil, http.StatusNotFound, "not_found")
	other.ask(other.mac, http.MethodPost, "/me/runs/run_next/stop", nil, http.StatusNotFound, nil)
	other.ask(other.mac, http.MethodPost, "/me/runs/run_next/narrow", testkit.GivenIn([]string{}), http.StatusNotFound, nil)
	other.ask(other.mac, http.MethodPost, "/me/runs", newRun("run_theirs", map[string]any{"continues_run_id": "run_every"}), http.StatusNotFound, nil)
	if got := f.state("run_next"); got != "running false" {
		t.Fatalf("another person's stop = %s", got)
	}
}

func TestARunAsksAndTakesItBack(t *testing.T) {
	f := newOwnRuns(t, attackServer(t), "asks")
	run, beside := f.start("run_asks", nil), f.start("run_beside_asks", nil)
	ask := map[string]any{"action": "teams.task_create", "summary": "May I make a task?", "space_id": f.space.ID, "ttl_seconds": 86400}
	var first, again struct {
		ID        string    `json:"id"`
		State     string    `json:"state"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	f.ask(run.Pass.Token, http.MethodPost, "/me/bots/questions", ask, http.StatusCreated, &first, "Idempotency-Key", "call_1")
	replay := f.ask(run.Pass.Token, http.MethodPost, "/me/bots/questions", ask, http.StatusCreated, &again, "Idempotency-Key", "call_1")
	if first.State != "pending" || again.ID != first.ID || replay.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("a question asked twice with one key = %+v and %+v", first, again)
	}
	// The question names the computer of its run, whatever the run says, for the lists and by itself.
	var asked struct {
		DeviceID string `json:"device_id"`
	}
	var open struct {
		Questions []struct {
			ID       string `json:"id"`
			DeviceID string `json:"device_id"`
		} `json:"questions"`
	}
	f.ask(f.phone, http.MethodGet, "/me/bots/questions/"+first.ID, nil, http.StatusOK, &asked)
	f.ask(f.phone, http.MethodGet, "/me/bots/questions", nil, http.StatusOK, &open)
	if asked.DeviceID != runMacID || len(open.Questions) != 1 || open.Questions[0].DeviceID != runMacID {
		t.Fatalf("the question asks from %q, and in the list %+v", asked.DeviceID, open.Questions)
	}
	path := "/me/bots/questions/" + first.ID + "/withdraw"
	f.ask(beside.Pass.Token, http.MethodPost, path, nil, http.StatusNotFound, "not_found")
	// Only a run takes its question back. A person answers it.
	f.ask(f.mac, http.MethodPost, path, nil, http.StatusForbidden, nil)
	for range 2 {
		f.ask(run.Pass.Token, http.MethodPost, path, nil, http.StatusOK, &again)
		if again.ID != first.ID || again.State != "canceled" {
			t.Fatalf("a question taken back = %+v", again)
		}
	}
}

func TestABotStartsOnWhatAnotherAskedFor(t *testing.T) {
	f := newOwnRuns(t, attackServer(t), "gives")
	helper := f.bot + "b2"
	f.addBot(helper)
	job := func(id, bot string, status int, out any) {
		t.Helper()
		f.ask(f.mac, http.MethodPost, "/me/bots/"+bot+"/jobs", map[string]any{"id": id, "session_id": "talk_" + id, "device_id": runMacID, "state": "running", "title": "A job"}, status, out)
	}
	state := func(exchange string) (got struct {
		State   string `json:"state"`
		ToJobID string `json:"to_job_id"`
	}) {
		t.Helper()
		f.ask(f.mac, http.MethodGet, "/me/bots/exchanges/"+exchange, nil, http.StatusOK, &got)
		return got
	}
	give := func(id string) {
		t.Helper()
		f.ask(f.mac, http.MethodPost, "/me/bots/exchanges/delegate", map[string]any{"id": id, "from_bot_id": f.bot, "to_bot_id": helper,
			"from_job_id": "job_gives", "device_id": runMacID, "request_text": "Look at it"}, http.StatusCreated, nil)
		if got := state(id); got.State != "queued" {
			t.Fatalf("a new exchange = %+v", got)
		}
	}
	job("job_gives", f.bot, http.StatusCreated, nil)
	f.start("job_gives", map[string]any{"kind": "bot", "bot_id": f.bot, "job_id": "job_gives"})
	take := func(id, exchange string) map[string]any {
		return newRun(id, map[string]any{"kind": "bot", "bot_id": helper, "job_id": id, "exchange_id": exchange})
	}

	// Starting the run is what moves the exchange on.
	give("ex_taken")
	job("job_taken", helper, http.StatusCreated, nil)
	taken := f.start("job_taken", take("job_taken", "ex_taken"))
	if taken.Run.ParentRunID != "job_gives" || taken.Run.RootRunID != "job_gives" || taken.Run.Depth != 1 {
		t.Fatalf("a job another Bot asked for = %+v", taken)
	}
	if got := state("ex_taken"); got.State != "running" || got.ToJobID != "job_taken" {
		t.Fatalf("its exchange = %+v", got)
	}
	f.ask(f.mac, http.MethodPatch, "/me/bots/exchanges/ex_taken", map[string]any{"state": "running", "to_job_id": "job_taken"}, http.StatusOK, nil)

	// One that was canceled first starts nothing, whether its job was made already or not.
	f.ask(f.mac, http.MethodPatch, "/me/runs/job_taken", map[string]any{"state": "done"}, http.StatusOK, nil)
	f.ask(f.mac, http.MethodPost, "/me/bots/"+helper+"/jobs/job_taken/complete", map[string]any{"state": "completed"}, http.StatusOK, nil)
	give("ex_canceled")
	job("job_canceled", helper, http.StatusCreated, nil)
	f.ask(f.phone, http.MethodPost, "/me/bots/exchanges/ex_canceled/cancel", nil, http.StatusOK, nil)
	f.ask(f.mac, http.MethodPost, "/me/runs", take("job_canceled", "ex_canceled"), http.StatusConflict, "exchange_not_open")
	if got := state("ex_canceled"); got.State != "canceled" || got.ToJobID != "" {
		t.Fatalf("a canceled exchange = %+v", got)
	}

	// The asker was stopped: that says so, and a job that was made for it is over.
	give("ex_stopped")
	f.ask(f.mac, http.MethodPost, "/me/bots/"+helper+"/jobs", map[string]any{"id": "job_stopped", "session_id": "talk_job_stopped", "device_id": runMacID,
		"state": "running", "title": "A job", "parent_job_id": "job_gives", "origin_kind": "bot"}, http.StatusCreated, nil)
	f.ask(f.phone, http.MethodPost, "/me/runs/job_gives/stop", nil, http.StatusNoContent, nil)
	f.ask(f.mac, http.MethodPost, "/me/runs", take("job_canceled", "ex_stopped"), http.StatusConflict, "run_stopped")
	f.ask(f.mac, http.MethodPost, "/me/runs", take("job_stopped", "ex_stopped"), http.StatusConflict, "job_not_active")
	if got := state("ex_stopped"); got.State != "canceled" {
		t.Fatalf("the exchange of a stopped run = %+v", got)
	}
	// Its job never got as far as a run, and is stopped all the same.
	var stopped struct {
		State string `json:"state"`
	}
	if f.ask(f.mac, http.MethodGet, "/me/bots/"+helper+"/jobs/job_stopped", nil, http.StatusOK, &stopped); stopped.State != "stopped" {
		t.Fatalf("the job of a stopped run = %+v", stopped)
	}
}

func TestABotOnlySeesItsGroups(t *testing.T) {
	f := newOwnRuns(t, attackServer(t), "groups")
	for _, id := range []string{"b2", "b3"} {
		f.addBot(f.bot + id)
	}
	mine, theirs := "grp_mine_"+attackRun, "grp_theirs_"+attackRun
	f.ask(f.mac, http.MethodPost, "/me/bot-groups", map[string]any{"id": mine, "name": "Mine", "bot_ids": []string{f.bot, f.bot + "b2"}}, http.StatusCreated, nil)
	f.ask(f.mac, http.MethodPost, "/me/bot-groups", map[string]any{"id": theirs, "name": "Theirs", "bot_ids": []string{f.bot + "b2", f.bot + "b3"}}, http.StatusCreated, nil)
	f.ask(f.mac, http.MethodPost, "/me/bots/"+f.bot+"/jobs", map[string]any{"id": "job_groups", "session_id": "thr_" + f.bot, "device_id": runMacID, "state": "running", "title": "A job"}, http.StatusCreated, nil)
	pass := f.start("job_groups", map[string]any{"kind": "bot", "bot_id": f.bot, "job_id": "job_groups"}).Pass.Token
	f.ask(pass, http.MethodGet, "/me/runs/document?page=bots", nil, http.StatusOK, nil)
	var list struct {
		Groups []struct {
			ID string `json:"id"`
		} `json:"groups"`
	}
	if f.ask(pass, http.MethodGet, "/me/bot-groups", nil, http.StatusOK, &list); len(list.Groups) != 1 || list.Groups[0].ID != mine {
		t.Fatalf("a Bot's groups = %+v", list)
	}
	f.ask(pass, http.MethodGet, "/me/bot-groups/"+mine+"/messages", nil, http.StatusOK, nil)
	f.ask(pass, http.MethodGet, "/me/bot-groups/"+theirs, nil, http.StatusNotFound, "not_found")
	f.ask(pass, http.MethodGet, "/me/bot-groups/"+theirs+"/messages", nil, http.StatusNotFound, "not_found")
	if f.ask(f.mac, http.MethodGet, "/me/bot-groups", nil, http.StatusOK, &list); len(list.Groups) != 2 {
		t.Fatalf("the owner's groups = %+v", list)
	}
}

func TestSeveralCalendarChangesAreMadeTogether(t *testing.T) {
	f := newOwnRuns(t, attackServer(t), "plans")
	start := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Hour)
	add := func(title string) map[string]any {
		return map[string]any{"op": "create", "kind": "event", "title": title, "start_at": start, "end_at": start.Add(time.Hour)}
	}
	events := func() (count int) {
		t.Helper()
		if err := f.server.Database.Conn.QueryRow(`SELECT count(*) FROM owner_calendar_events WHERE owner_user_id=$1`, f.userID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	f.ask(f.mac, http.MethodPost, "/me/calendar/changes", map[string]any{"items": []any{add("One"), add("Two"), map[string]any{"op": "trash", "event_id": "evt_nowhere"}}}, http.StatusNotFound, nil)
	if n := events(); n != 0 {
		t.Fatalf("a change that failed left %d events", n)
	}
	f.ask(f.mac, http.MethodPost, "/me/calendar/changes", map[string]any{"items": []any{add("One"), add("Two")}}, http.StatusOK, nil)
	if n := events(); n != 2 {
		t.Fatalf("two changes made %d events", n)
	}
}

func TestMovingAMessageNeedsTheSecondFactor(t *testing.T) {
	f := newOwnRuns(t, attackServer(t), "moves")
	id, args := "message_to_move_"+attackRun, `{"session":"sess_moves","prompt":"Go on"}`
	proof := f.phone.Key.HostProof(security.HostRequest{RequestID: id, Target: runMacID, Op: db.OpConversationMessage, Args: []byte(args)})
	move := map[string]any{"target_device_id": runMacID, "op": db.OpConversationMessage, "args": args, "proof": proof}
	f.ask(f.phone, http.MethodPost, "/me/queued-messages/"+id+"/move", move, http.StatusForbidden, "two_factor_required")
	// With it on, the answer is about the message itself.
	if err := f.server.Database.StartSecondFactor(t.Context(), f.userID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if err := f.server.Database.UseSecondFactorStep(t.Context(), f.userID, 1, true, nil); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE account_devices SET remote_control=true WHERE user_id=$1`, f.userID)
	f.ask(f.phone, http.MethodPost, "/me/queued-messages/"+id+"/move", move, http.StatusNotFound, nil)
}

// What the program on a computer sends, word for word. It names what it leaves out as null or as nothing.
func TestTheProgramsOwnWordsAreUnderstood(t *testing.T) {
	server := attackServer(t)
	f := newOwnRuns(t, server, "words")
	defer f.exec(`DELETE FROM owner_runs WHERE owner_user_id=$1`, f.userID)
	other := "bot_words_other"
	f.addBot(other)
	type words = map[string]any

	var page struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Revision int    `json:"revision"`
		Sources  []any  `json:"sources_json"`
	}
	f.ask(f.mac, http.MethodPost, "/me/pages", words{"title": "Notes", "body": "Text", "sources_json": []any{words{"url": "https://example.com"}}, "not_checked_json": nil}, http.StatusCreated, &page)
	f.ask(f.mac, http.MethodPatch, "/me/pages/"+page.ID, words{"expected_revision": page.Revision, "title": "Notes 2", "body": nil, "sources_json": nil, "not_checked_json": nil}, http.StatusOK, &page)
	if page.Title != "Notes 2" || len(page.Sources) != 1 {
		t.Fatalf("a page with another title = %+v", page)
	}

	f.ask(f.mac, http.MethodPost, "/me/bots/"+f.bot+"/jobs", words{"id": "job_words", "session_id": "thr_words", "device_id": runMacID, "state": "running"}, http.StatusCreated, nil)
	pass := f.start("job_words", words{"kind": "bot", "bot_id": f.bot, "job_id": "job_words", "session_id": "thr_words"}).Pass.Token
	f.ask(pass, http.MethodGet, "/me/runs/document?page=bots&space_id=", nil, http.StatusOK, nil)
	for _, page := range []string{"tasks", "social"} {
		f.ask(pass, http.MethodGet, "/me/runs/document?page="+page+"&space_id="+f.space.ID, nil, http.StatusOK, nil)
	}
	for _, check := range []words{
		{"action": "teams.task_create", "page": "tasks", "rule": "create", "space_id": f.space.ID, "place": "", "audience": "space", "outside_text": false, "read_outside": []string{}},
		{"action": "spaces.messages_read", "page": "social", "rule": "read", "space_id": f.space.ID, "place": "channel:" + f.space.ID, "audience": "owner", "outside_text": false, "read_outside": nil},
		{"action": "bots.ask", "page": "bots", "rule": "ask_bots", "space_id": "", "place": "", "audience": "owner", "outside_text": false, "read_outside": []string{}},
	} {
		var decided struct{ Decision string }
		f.ask(pass, http.MethodPost, "/me/runs/check", check, http.StatusOK, &decided)
		if decided.Decision == "" {
			t.Fatalf("nothing was decided about %v", check)
		}
	}
	for id, audience := range map[string]string{"call_words_1": "space", "call_words_2": "owner"} {
		f.ask(pass, http.MethodPost, "/me/bots/questions", words{"id": id, "kind": "approval", "bot_id": f.bot, "job_id": "job_words", "run_id": "job_words", "session_id": "thr_words",
			"page": "tasks", "rule": "create", "space_id": f.space.ID, "place": "", "action": "teams.task_create", "summary": "May I?", "details_json": words{"title": "One"},
			"taint_sources": []string{}, "audience": audience, "ttl_seconds": 86400}, http.StatusCreated, nil)
	}

	delegate := words{"id": "ex_words", "kind": "delegate", "to_bot_id": other, "device_id": runMacID, "parent_run_id": "job_words", "request_text": "Look at it",
		"taint_private": false, "taint_outside": false, "taint_sources": []string{}, "ttl_seconds": 86400}
	var asked struct {
		FromJobID string `json:"from_job_id"`
	}
	f.ask(f.mac, http.MethodPost, "/me/bots/exchanges/delegate", words{"id": "ex_words_app", "from_bot_id": f.bot, "to_bot_id": other, "device_id": runMacID, "parent_run_id": "job_words", "request_text": "x"}, http.StatusCreated, &asked)
	if asked.FromJobID != "job_words" {
		t.Fatalf("a request of a job comes from %q", asked.FromJobID)
	}
	f.ask(pass, http.MethodPost, "/me/bots/exchanges/delegate", delegate, http.StatusCreated, &asked)
	delegate["id"], delegate["parent_run_id"] = "ex_words_2", "job_of_another"
	f.ask(pass, http.MethodPost, "/me/bots/exchanges/delegate", delegate, http.StatusForbidden, "run_pass_forbidden")

	docs, err := server.Database.PagePermits(t.Context(), f.userID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		if doc.Page == "library" {
			if _, err := server.Database.ChangePagePermit(t.Context(), f.userID, f.space.ID, doc.Page, doc.Revision, json.RawMessage(`{"change":{"create":"yes"}}`)); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.ask(pass, http.MethodGet, "/me/runs/document?page=library&space_id="+f.space.ID, nil, http.StatusOK, nil)
	upload, err := server.Database.StartArtifactUpload(t.Context(), f.userID, f.space.ID, strings.Repeat("a", 64), 4, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Database.MarkArtifactUploadLanded(t.Context(), f.userID, f.space.ID, upload.Upload.ID); err != nil {
		t.Fatal(err)
	}
	var file struct{ ID string }
	plans := words{"name": "Plans.md", "mime": "text/markdown", "upload_id": upload.Upload.ID}
	f.ask(f.mac, http.MethodPost, "/spaces/"+f.space.ID+"/artifacts", plans, http.StatusBadRequest, nil)
	f.ask(pass, http.MethodPost, "/spaces/"+f.space.ID+"/artifacts", plans, http.StatusCreated, &file)
	if !db.ValidArtifactID(file.ID) {
		t.Fatalf("what an agent saved is called %q", file.ID)
	}
	var byAgent bool
	if err := server.Database.Conn.QueryRow(`SELECT COALESCE((payload->>'by_agent')::boolean,false) FROM space_events WHERE entity_id=$1 AND event_type='artifact.changed'`, file.ID).Scan(&byAgent); err != nil || !byAgent {
		t.Fatalf("a file saved with a run's pass is an agent's: %v, %v", byAgent, err)
	}
}
