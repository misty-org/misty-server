package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

const keyedMac = "dev_10000001-0000-4000-8000-000000000000"

// keyedFixture is one person with a Space their agents may change, and a handler that does as the body says.
type keyedFixture struct {
	t        *testing.T
	database *db.Database
	router   chi.Router
	user     *db.User
	space    *db.Space
	run      *db.StartedRun
	// hold is where a "slow" change waits, and begun hears that it is there.
	hold, begun chan struct{}
}

func newKeyedFixture(t *testing.T) *keyedFixture {
	t.Helper()
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	f := &keyedFixture{t: t, database: testkit.OpenDatabase(t), hold: make(chan struct{}), begun: make(chan struct{}, 100)}
	f.router = chi.NewRouter()
	f.router.Route("/v1", func(r chi.Router) {
		r.Use(RunPassMiddleware(f.database))
		r.Post("/spaces/{spaceID}/tasks", f.ServeHTTP)
		r.Post("/spaces/{spaceID}/projects", f.ServeHTTP)
	})
	var err error
	if f.user, err = f.database.CreateUserWithUsername("keyed", "keyed@example.com", "password123"); err != nil {
		t.Fatal(err)
	}
	if f.space, err = f.database.TestingCreateSpace(t.Context(), f.user.ID, "Shared Work"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.Conn.Exec(`INSERT INTO account_devices(user_id,device_id,name,platform,confirmed_at,last_seen_at)
		VALUES($1,$2,'Mac','macos',now(),now())`, f.user.ID, keyedMac); err != nil {
		t.Fatal(err)
	}
	f.rules(`{"change":{"create":"yes","edit":"yes","organize":"yes"}}`)
	f.run = f.start(db.StartRunInput{ID: "run_keyed", Given: permit.Open()})
	return f
}

func (f *keyedFixture) rules(rules string) {
	f.t.Helper()
	f.rulesOf(agentrules.Tasks, rules)
}

func (f *keyedFixture) rulesOf(page, rules string) {
	f.t.Helper()
	docs, err := f.database.PagePermits(f.t.Context(), f.user.ID, f.space.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, doc := range docs {
		if doc.Page == page {
			if _, err := f.database.ChangePagePermit(f.t.Context(), f.user.ID, f.space.ID, doc.Page, doc.Revision, json.RawMessage(rules)); err != nil {
				f.t.Fatal(err)
			}
		}
	}
}

func (f *keyedFixture) start(in db.StartRunInput) *db.StartedRun {
	f.t.Helper()
	started := f.startIn(in)
	f.read(started.Run)
	return started
}

func (f *keyedFixture) startIn(in db.StartRunInput) *db.StartedRun {
	f.t.Helper()
	in.Kind, in.DeviceID = "agent", keyedMac
	started, err := f.database.StartRun(f.t.Context(), f.user.ID, in)
	if err != nil {
		f.t.Fatal(err)
	}
	return started
}

func (f *keyedFixture) read(run *db.OwnerRun) {
	f.t.Helper()
	if _, err := f.database.RunPagePermit(f.t.Context(), run, f.space.ID, agentrules.Tasks); err != nil {
		f.t.Fatal(err)
	}
}

func (f *keyedFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct{ Mode, Title string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	save := func(ctx context.Context) error {
		_, err := f.database.CreatePage(ctx, f.user.ID, db.CreateOwnerPageInput{Title: body.Title})
		return err
	}
	fail := func(status int) { writeJSON(w, status, map[string]string{"code": body.Mode}) }
	switch body.Mode {
	case "bad":
		fail(http.StatusBadRequest)
		return
	case "rolled_back":
		_ = f.database.Together(r.Context(), func(ctx context.Context) error { return errors.Join(save(ctx), errors.New("halfway")) })
		fail(http.StatusInternalServerError)
		return
	case "kept":
		_ = save(r.Context())
		fail(http.StatusInternalServerError)
		return
	case "panics":
		_ = save(r.Context())
		panic("halfway")
	case "slow":
		f.begun <- struct{}{}
		<-f.hold
	}
	if err := save(r.Context()); err != nil {
		fail(http.StatusInternalServerError)
		return
	}
	answer := map[string]string{"title": body.Title, "at": time.Now().Format(time.RFC3339Nano)}
	if body.Mode == "long" {
		answer["long"] = strings.Repeat("x", maxRunAnswerBytes)
	}
	writeJSON(w, http.StatusCreated, answer)
}

type keyedAsk struct {
	pass, key, approval, mode, title, path, method string
	ctx                                            context.Context
}

func (f *keyedFixture) do(ask keyedAsk) (answer *httptest.ResponseRecorder) {
	raw, _ := json.Marshal(map[string]string{"mode": ask.mode, "title": ask.title})
	path := ask.path
	if path == "" {
		path = "/v1/spaces/" + f.space.ID + "/tasks"
	}
	request := httptest.NewRequest(cmp.Or(ask.method, http.MethodPost), path, strings.NewReader(string(raw)))
	if ask.ctx != nil {
		request = request.WithContext(ask.ctx)
	}
	if ask.pass == "" {
		ask.pass = f.run.Pass.Token
	}
	request.Header.Set("Authorization", "Bearer "+ask.pass)
	if ask.key != "" {
		request.Header.Set(RunRequestKeyHeader, ask.key)
	}
	if ask.approval != "" {
		request.Header.Set("Misty-Approval", ask.approval)
	}
	answer = httptest.NewRecorder()
	defer func() {
		if recover() != nil {
			answer.Code = 0
		}
	}()
	f.router.ServeHTTP(answer, request)
	return answer
}

func (f *keyedFixture) saved(title string) int {
	f.t.Helper()
	return f.count(`SELECT count(*) FROM owner_pages WHERE title=$1`, title)
}

func (f *keyedFixture) count(query string, args ...any) (count int) {
	f.t.Helper()
	if err := f.database.Conn.QueryRow(query, args...).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (f *keyedFixture) want(what string, answer *httptest.ResponseRecorder, status int, code string) {
	f.t.Helper()
	if answer.Code != status || (code != "" && !strings.Contains(answer.Body.String(), `"code":"`+code+`"`)) {
		f.t.Fatalf("%s = %d %.200s, want %d %s", what, answer.Code, answer.Body.String(), status, code)
	}
}

func TestAChangeWithAKeyIsMadeOnce(t *testing.T) {
	f := newKeyedFixture(t)
	once := keyedAsk{key: "K", title: "Once"}
	var wait sync.WaitGroup
	begin := make(chan struct{})
	answers := make([]*httptest.ResponseRecorder, 50)
	for n := range answers {
		wait.Go(func() {
			<-begin
			answers[n] = f.do(once)
		})
	}
	close(begin)
	wait.Wait()
	first := ""
	for _, answer := range answers {
		switch answer.Code {
		case http.StatusCreated:
			if first == "" {
				first = answer.Body.String()
			}
			if answer.Body.String() != first {
				t.Fatalf("two answers: %s and %s", first, answer.Body.String())
			}
		case http.StatusConflict:
			f.want("one while the first goes on", answer, http.StatusConflict, "request_in_progress")
		default:
			t.Fatalf("one of 50 = %d %s", answer.Code, answer.Body.String())
		}
	}
	if saved := f.saved("Once"); first == "" || saved != 1 {
		t.Fatalf("50 identical requests made %d pages", saved)
	}
	again := f.do(once)
	if again.Code != http.StatusCreated || again.Body.String() != first || again.Header().Get(RunRequestReplayedHeader) != "true" ||
		!strings.HasPrefix(again.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("asking again = %d %s %v", again.Code, again.Body.String(), again.Header())
	}
	if n := f.count(`SELECT count(*) FROM owner_run_changes`); n != 1 {
		t.Fatalf("one change counted %d times", n)
	}

	f.want("the same key with other words", f.do(keyedAsk{key: "K", title: "Other"}), http.StatusUnprocessableEntity, "idempotency_key_reused")
	f.want("the same key on another route", f.do(keyedAsk{key: "K", title: "Once", path: "/v1/spaces/" + f.space.ID + "/projects"}),
		http.StatusUnprocessableEntity, "idempotency_key_reused")
	f.want("a key nobody can read", f.do(keyedAsk{key: strings.Repeat("k", 300), title: "Once"}), http.StatusBadRequest, "invalid_idempotency_key")
	// One call that makes several changes numbers them.
	for _, key := range []string{"K#2", "K#3"} {
		f.want(key, f.do(keyedAsk{key: key, title: "Once"}), http.StatusCreated, "")
	}
	if saved := f.saved("Once"); saved != 3 {
		t.Fatalf("three changes of one call made %d pages", saved)
	}
	// The family shares its keys, and nobody else does.
	child, other := f.start(db.StartRunInput{ID: "run_child", ParentRunID: "run_keyed", Given: permit.Open()}), f.start(db.StartRunInput{ID: "run_other", Given: permit.Open()})
	if answer := f.do(keyedAsk{key: "K", title: "Once", pass: child.Pass.Token}); answer.Header().Get(RunRequestReplayedHeader) != "true" {
		t.Fatalf("a child's request = %d %s", answer.Code, answer.Body.String())
	}
	// One that may not work in this Space hears nothing of what was done there.
	narrow := f.startIn(db.StartRunInput{ID: "run_narrow", ParentRunID: "run_keyed", Given: testkit.GivenIn([]string{})})
	if answer := f.do(keyedAsk{key: "K", title: "Once", pass: narrow.Pass.Token}); answer.Code != http.StatusForbidden || strings.Contains(answer.Body.String(), "Once") {
		t.Fatalf("a child without this Space = %d %s", answer.Code, answer.Body.String())
	}
	if answer := f.do(keyedAsk{key: "K", title: "Once", pass: other.Pass.Token}); answer.Code != http.StatusCreated || answer.Header().Get(RunRequestReplayedHeader) != "" {
		t.Fatalf("another family's request = %d %s", answer.Code, answer.Body.String())
	}
	// Without a key every request is its own.
	for range 2 {
		f.want("no key", f.do(keyedAsk{title: "Loose"}), http.StatusCreated, "")
	}
	if saved := f.saved("Loose"); saved != 2 {
		t.Fatalf("two requests without a key made %d pages", saved)
	}
	var kept string
	if err := f.database.Conn.QueryRow(`SELECT encode(answer,'escape') FROM owner_run_requests WHERE key='K' AND root_run_id='run_keyed'`).Scan(&kept); err != nil || strings.Contains(kept, "Once") {
		t.Fatalf("the kept answer can be read: %q, %v", kept, err)
	}
}

func TestAFailedChangeCanBeAskedForAgain(t *testing.T) {
	f := newKeyedFixture(t)
	changes := func() int { return f.count(`SELECT count(*) FROM owner_run_changes`) }

	f.want("a bad request", f.do(keyedAsk{key: "K1", mode: "bad", title: "One"}), http.StatusBadRequest, "bad")
	f.want("the same key done right", f.do(keyedAsk{key: "K1", title: "One"}), http.StatusCreated, "")

	for range 2 {
		f.want("a change that was rolled back", f.do(keyedAsk{key: "K2", mode: "rolled_back", title: "Two"}), http.StatusInternalServerError, "rolled_back")
	}
	if f.saved("Two") != 0 || changes() != 1 {
		t.Fatalf("rolled back twice left %d pages and %d counted changes", f.saved("Two"), changes())
	}
	f.want("the resend", f.do(keyedAsk{key: "K2", title: "Two"}), http.StatusCreated, "")

	// Something was kept and the answer was an error, so nobody can say what was done. It never runs again.
	f.want("an error after a change", f.do(keyedAsk{key: "K3", mode: "kept", title: "Three"}), http.StatusInternalServerError, "kept")
	for range 2 {
		f.want("its resend", f.do(keyedAsk{key: "K3", mode: "kept", title: "Three"}), http.StatusConflict, "request_unknown")
	}
	if answer := f.do(keyedAsk{key: "K4", mode: "panics", title: "Four"}); answer.Code != 0 {
		t.Fatalf("a crash = %d", answer.Code)
	}
	f.want("its resend", f.do(keyedAsk{key: "K4", mode: "panics", title: "Four"}), http.StatusConflict, "request_unknown")
	f.want("a very long answer", f.do(keyedAsk{key: "K5", mode: "long", title: "Five"}), http.StatusCreated, "")
	f.want("its resend", f.do(keyedAsk{key: "K5", mode: "long", title: "Five"}), http.StatusConflict, "request_unknown")
	for _, title := range []string{"Three", "Four", "Five"} {
		if saved := f.saved(title); saved != 1 {
			t.Errorf("%s was made %d times", title, saved)
		}
	}

	// The server went away in the middle: first it may still be going on, later nobody knows.
	f.want("one", f.do(keyedAsk{key: "K6", title: "Six"}), http.StatusCreated, "")
	for state, until := range map[string]string{"request_in_progress": "1 minute", "request_unknown": "-1 minute"} {
		if _, err := f.database.Conn.Exec(`UPDATE owner_run_requests SET state='started',busy_until=now()+$1::interval WHERE key='K6'`, until); err != nil {
			t.Fatal(err)
		}
		f.want("after a crash", f.do(keyedAsk{key: "K6", title: "Six"}), http.StatusConflict, state)
	}
}

func TestAChangeGoesOnWhenItsComputerHangsUp(t *testing.T) {
	f := newKeyedFixture(t)
	ctx, hangUp := context.WithCancel(t.Context())
	slow := keyedAsk{key: "K", mode: "slow", title: "Slow", ctx: ctx}
	done := make(chan struct{})
	go func(slow keyedAsk) {
		defer close(done)
		f.do(slow)
	}(slow)
	select {
	case <-f.begun:
	case <-done:
		t.Fatal("the change never began")
	}
	hangUp()
	slow.ctx = nil
	f.want("asking while it goes on", f.do(slow), http.StatusConflict, "request_in_progress")
	close(f.hold)
	<-done
	if answer := f.do(slow); answer.Code != http.StatusCreated || answer.Header().Get(RunRequestReplayedHeader) != "true" || f.saved("Slow") != 1 {
		t.Fatalf("asking afterwards = %d %s, made %d times", answer.Code, answer.Body.String(), f.saved("Slow"))
	}
}

func TestAYesAndAResend(t *testing.T) {
	f := newKeyedFixture(t)
	f.rules(`{"change":{"create":"ask"}}`)
	f.read(f.run.Run)
	yes := func(state string) string {
		t.Helper()
		question, err := f.database.CreateBotQuestion(t.Context(), f.user.ID, db.CreateBotQuestionInput{RunID: f.run.Run.ID, Action: "teams.task_create", Summary: "May I?", SpaceID: f.space.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.Conn.Exec(`UPDATE owner_bot_questions SET state=$2,answer_signature='signed',answered_at=now() WHERE id=$1`, question.ID, state); err != nil {
			t.Fatal(err)
		}
		return question.ID
	}
	f.want("without a yes", f.do(keyedAsk{key: "K", title: "One"}), http.StatusForbidden, "approval_required")
	once := yes("allowed_once")
	f.want("a change that was rolled back", f.do(keyedAsk{key: "K", approval: once, mode: "rolled_back", title: "One"}), http.StatusInternalServerError, "")
	f.want("its resend", f.do(keyedAsk{key: "K", approval: once, title: "One"}), http.StatusCreated, "")
	if answer := f.do(keyedAsk{key: "K", approval: once, title: "One"}); answer.Code != http.StatusCreated || answer.Header().Get(RunRequestReplayedHeader) != "true" {
		t.Fatalf("another resend = %d %s", answer.Code, answer.Body.String())
	}
	f.want("a new change with the used yes", f.do(keyedAsk{key: "K2", approval: once, title: "One"}), http.StatusForbidden, "approval_required")
	if saved := f.saved("One"); saved != 1 {
		t.Fatalf("a yes for once made %d pages", saved)
	}
	always := yes("allowed_run")
	for n := range 3 {
		f.want("a yes for the whole run", f.do(keyedAsk{key: fmt.Sprintf("R%d", n), approval: always, title: "Many"}), http.StatusCreated, "")
	}
	if saved := f.saved("Many"); saved != 3 {
		t.Fatalf("a yes for the whole run made %d pages", saved)
	}
	if n := f.count(`SELECT count(*) FROM owner_run_changes`); n != 4 {
		t.Fatalf("four changes counted as %d", n)
	}
}
