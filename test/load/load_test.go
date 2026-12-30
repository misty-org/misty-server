// Package load measures how fast the server answers with a realistic amount of data. It is off unless MISTY_LOAD=1, needs an
// empty, migrated database whose name contains "test" or "load", and leaves its data there.
package load

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const (
	spaces          = 40
	peoplePerSpace  = 15
	channelsPer     = 5
	messagesPer     = 1000
	tasksPerSpace   = 500
	turnsPerOwner   = 3000
	peopleAtOnce    = 24
	measuredFor     = 3 * time.Second
	turnsPerSession = 50
)

type person struct {
	session testkit.BoundSession
	address string
	space   int
	owner   bool
}

type place struct {
	id       string
	channels []string
}

type world struct {
	server *app.Server
	places []place
	people []person
	owners []person
	nonce  atomic.Int64
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fill(t *testing.T, server *app.Server) *world {
	t.Helper()
	ctx := t.Context()
	database := server.Database
	w := &world{server: server}
	for s := range spaces {
		var at place
		for p := range peoplePerSpace {
			user, err := database.CreateUserWithUsername(fmt.Sprintf("load_%d_%d", s, p), fmt.Sprintf("load_%d_%d@load.test", s, p), "correct horse battery staple")
			must(t, err)
			someone := person{session: testkit.NewDeviceSession(t, database, user.ID, "Mac", ""), space: s, owner: p == 0,
				address: fmt.Sprintf("198.%d.%d.%d:4000", 18+s/250, s, p+1)}
			if p == 0 {
				space, err := database.TestingCreateSpace(ctx, user.ID, fmt.Sprintf("Load %d", s))
				must(t, err)
				at.id = space.ID
				for c := range channelsPer {
					channel, err := database.CreateSpaceConversation(ctx, user.ID, space.ID, fmt.Sprintf("channel-%d", c), nil)
					must(t, err)
					at.channels = append(at.channels, channel.ID)
				}
				w.owners = append(w.owners, someone)
			} else {
				invite, err := database.TestingInviteToSpace(ctx, w.owners[s].session.UserID, at.id, user.Email)
				must(t, err)
				_, err = database.RespondToSpaceInvite(ctx, user.ID, invite.ID, true)
				must(t, err)
			}
			w.people = append(w.people, someone)
		}
		w.places = append(w.places, at)
	}
	bulk := func(statement string, args ...any) {
		t.Helper()
		must(t, database.WithRLSContext(ctx, db.ServiceRLSSettings(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, statement, args...)
			return err
		}))
	}
	for s, at := range w.places {
		owner := w.owners[s].session.UserID
		for _, channel := range at.channels {
			bulk(`INSERT INTO space_messages(id,space_id,sender_user_id,conversation_id,content,created_at)
				SELECT 'msg_'||$3||'_'||n,$1,$2,$3,jsonb_build_array(jsonb_build_object('type','text','text','Message '||n||' about the release and what is left to do')),
				       now()-(($4-n)||' minutes')::interval FROM generate_series(1,$4::int) n`, at.id, owner, channel, messagesPer)
		}
		bulk(`INSERT INTO owner_workspaces(id,server_id,owner_user_id) VALUES('work_'||$2,'srv',$1)`, owner, s)
		bulk(`INSERT INTO owner_agent_sessions(id,server_id,owner_user_id,workspace_id,device_id,engine_id,title)
			SELECT 'ses_'||$2||'_'||n,'srv',$1,'work_'||$2,'dev_load','claude','Chat '||n FROM generate_series(0,$3::int) n`, owner, s, turnsPerOwner/turnsPerSession-1)
		bulk(`INSERT INTO owner_agent_turns(owner_user_id,session_id,id,state,document,byte_size,started_at)
			SELECT $1,'ses_'||$2||'_'||(n/$4::int),'turn_'||n,'completed',jsonb_build_object('text',repeat(md5(n::text),40)),1300,now()-(n||' minutes')::interval
			FROM generate_series(0,$3::int-1) n`, owner, s, turnsPerOwner, turnsPerSession)
		bulk(`INSERT INTO space_tasks(id,space_id,team_id,number,title,status,rank,created_by_user_id)
			SELECT 'tsk_'||$2||'_'||n,$1,(SELECT id FROM space_teams WHERE space_id=$1 LIMIT 1),100000+n,'Task '||n,'todo',lpad(n::text,8,'0'),$4 FROM generate_series(1,$3::int) n`,
			at.id, s, tasksPerSpace, owner)
	}
	return w
}

type ask struct {
	name   string
	owners bool
	build  func(w *world, p person) (method, path string, body any)
}

func (w *world) channel(p person) (string, string) {
	at := w.places[p.space]
	return at.id, at.channels[rand.IntN(len(at.channels))]
}

var asks = []ask{
	{name: "who am I", build: func(*world, person) (string, string, any) { return http.MethodGet, "/v1/me", nil }},
	{name: "my Spaces", build: func(*world, person) (string, string, any) { return http.MethodGet, "/v1/spaces", nil }},
	{name: "read a channel", build: func(w *world, p person) (string, string, any) {
		space, channel := w.channel(p)
		return http.MethodGet, "/v1/spaces/" + space + "/conversations/" + channel + "/messages?limit=50", nil
	}},
	{name: "send a message", build: func(w *world, p person) (string, string, any) {
		space, channel := w.channel(p)
		return http.MethodPost, "/v1/spaces/" + space + "/conversations/" + channel + "/messages", map[string]any{
			"content":      []map[string]string{{"type": "text", "text": "A new message"}},
			"client_nonce": fmt.Sprintf("load-%d", w.nonce.Add(1)),
		}
	}},
	{name: "list tasks", build: func(w *world, p person) (string, string, any) {
		return http.MethodGet, "/v1/spaces/" + w.places[p.space].id + "/tasks", nil
	}},
	{name: "read a chat", owners: true, build: func(_ *world, p person) (string, string, any) {
		return http.MethodGet, fmt.Sprintf("/v1/me/agent-sessions/ses_%d_%d/turns?limit=20", p.space, rand.IntN(turnsPerOwner/turnsPerSession)), nil
	}},
	{name: "save a turn", owners: true, build: func(w *world, p person) (string, string, any) {
		return http.MethodPut, fmt.Sprintf("/v1/me/agent-sessions/ses_%d_%d/turns", p.space, rand.IntN(turnsPerOwner/turnsPerSession)), map[string]any{
			"turns": []map[string]any{{"id": fmt.Sprintf("live_%d", w.nonce.Add(1)), "state": "running", "started_at": time.Now().UTC(),
				"document": map[string]string{"text": strings.Repeat("what the agent said ", 100)}}},
		}
	}},
}

func (w *world) request(p person, a ask) *http.Request {
	method, path, body := a.build(w, p)
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	}
	request := httptest.NewRequest(method, path, reader)
	request.RemoteAddr = p.address
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "tauri://localhost")
	request.Header.Set("X-Misty-CSRF", "1")
	request.Header.Set("Authorization", "DPoP "+p.session.Access)
	bare, _, _ := strings.Cut(path, "?")
	request.Header.Set("DPoP", p.session.Key.Proof(method, bare, p.session.Access))
	return request
}

type result struct {
	name          string
	count         int
	p50, p95, p99 time.Duration
	refused       map[int]int
	sample        string
}

func (w *world) measure(ctx context.Context, a ask) result {
	var mu sync.Mutex
	var times []time.Duration
	out := result{name: a.name, refused: map[int]int{}}
	from := w.people
	if a.owners {
		from = w.owners
	}
	ctx, stop := context.WithTimeout(ctx, measuredFor)
	defer stop()
	var running sync.WaitGroup
	for range peopleAtOnce {
		running.Go(func() {
			for ctx.Err() == nil {
				request := w.request(from[rand.IntN(len(from))], a)
				recorder := httptest.NewRecorder()
				began := time.Now()
				w.server.Router.ServeHTTP(recorder, request)
				took := time.Since(began)
				mu.Lock()
				if recorder.Code < 300 {
					times = append(times, took)
				} else {
					out.refused[recorder.Code]++
					out.sample = recorder.Body.String()
				}
				mu.Unlock()
				// People pause between requests, so the server is busy but not saturated.
				time.Sleep(time.Duration(rand.IntN(60)) * time.Millisecond)
			}
		})
	}
	running.Wait()
	if len(times) == 0 {
		return out
	}
	slices.Sort(times)
	at := func(part float64) time.Duration { return times[int(float64(len(times)-1)*part)] }
	out.count, out.p50, out.p95, out.p99 = len(times), at(.5), at(.95), at(.99)
	return out
}

// statements is how many statements the database has run, or 0 without pg_stat_statements.
func statements(t *testing.T, database *db.Database) int64 {
	t.Helper()
	var total int64
	_ = database.Conn.QueryRowContext(t.Context(), `SELECT COALESCE(sum(calls),0)::bigint FROM pg_stat_statements`).Scan(&total)
	return total
}

func TestLoad(t *testing.T) {
	if os.Getenv("MISTY_LOAD") != "1" {
		t.Skip("set MISTY_LOAD=1 to measure the server")
	}
	testkit.ApplyDatabaseEnvironment(t)
	server, err := app.CreateServerWithStore(apitest.NewBlobStore("https://api.misty.test/v1"))
	must(t, err)
	must(t, server.MountHandlers())
	must(t, server.Database.Start())
	defer server.Database.Stop()
	began := time.Now()
	w := fill(t, server)
	t.Logf("filled in %s", time.Since(began).Round(time.Millisecond))
	_, err = server.Database.Conn.ExecContext(t.Context(), `ANALYZE`)
	must(t, err)
	for _, a := range asks {
		// The first ones open connections and fill caches.
		for range 20 {
			server.Router.ServeHTTP(httptest.NewRecorder(), w.request(w.owners[rand.IntN(len(w.owners))], a))
		}
		before := statements(t, server.Database)
		r := w.measure(t.Context(), a)
		trips := float64(statements(t, server.Database)-before) / float64(max(r.count, 1))
		t.Logf("%-16s %5d answers  half %7.1f ms  95%% %7.1f ms  99%% %7.1f ms  %5.1f statements  %v %.120s", r.name, r.count,
			float64(r.p50.Microseconds())/1000, float64(r.p95.Microseconds())/1000, float64(r.p99.Microseconds())/1000, trips, r.refused, r.sample)
	}
}
