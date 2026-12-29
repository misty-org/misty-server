package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
)

func startedServer(t *testing.T) *Server {
	t.Helper()
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("requires the disposable PostgreSQL from misty server test --isolated")
	}
	t.Setenv("MISTY_METRICS_TOKEN", "worker-metrics-token")
	testkit.ApplyDatabaseEnvironment(t)
	server, err := CreateServerWithStore(api.NewMemoryLibraryObjectStore())
	if err != nil {
		t.Fatal(err)
	}
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	if err := server.Database.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Database.Conn.Close() })
	return server
}

func TestEveryRetentionTaskRunsAgainstTheRealSchema(t *testing.T) {
	server := startedServer(t)
	tasks := retentionTasks(server)
	names := map[string]bool{}
	for _, task := range tasks {
		names[task.name] = true
	}
	for _, want := range []string{"library-expired", "space-data", "device-sign-in", "reports", "deleted-spaces", "library-objects",
		"bot-audit-log"} {
		if !names[want] {
			t.Errorf("retention has no %s task", want)
		}
	}
	for _, want := range db.BotHistory() {
		if !names[want] {
			t.Errorf("retention has no %s task", want)
		}
	}
	if err := runRetentionPass(context.Background(), tasks); err != nil {
		t.Fatal(err)
	}
}

func TestTheMinuteWorkClosesWhatNobodyFinished(t *testing.T) {
	server := startedServer(t)
	ctx := context.Background()
	// Nothing else may be over yet, so the numbers below are this test's own.
	worker := NewCalendarWorker(server.Database)
	if _, err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	user, err := server.Database.CreateUserWithUsername("minute_work", "minute_work@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	const mac = "dev_b1111111-1111-4111-8111-111111111111"
	for _, query := range []string{
		`INSERT INTO account_devices(user_id,device_id,name,platform,confirmed_at,last_seen_at) VALUES($1,$2,'Mac','macos',now(),now())`,
		`INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,default_device_id) SELECT id,'srv_test',$1,id,id,$2 FROM unnest(ARRAY['minute_a','minute_b']) id`,
		`INSERT INTO owner_bot_exchanges(id,owner_user_id,kind,from_bot_id,to_bot_id,from_job_id,prompt,state,expires_at)
			SELECT 'minute_ex',$1,'ask','minute_a','minute_b','minute_a','Do it','queued',now()-interval '1 minute' WHERE $2<>''`,
		`INSERT INTO owner_bot_questions(id,owner_user_id,bot_id,kind,action,summary,state,expires_at) SELECT 'minute_q',$1,'','approval','x','May I?','pending',now()-interval '1 minute' WHERE $2<>''`,
		`INSERT INTO owner_runs(id,owner_user_id,device_id,kind,session_id,root_run_id,title,started_at) VALUES('minute_run',$1,$2,'agent','','minute_run','',now()-interval '1 day')`,
		`INSERT INTO owner_bot_automations(id,owner_user_id,bot_id,device_id,name,cron_expr,prompt) VALUES('minute_auto',$1,'minute_a',$2,'Report','0 9 * * *','Do it')`,
		`INSERT INTO owner_bot_automation_runs(id,owner_user_id,automation_id,bot_id,device_id,scheduled_for,state,started_at)
			VALUES('minute_arun',$1,'minute_auto','minute_a',$2,now()-interval '3 days','running',now()-interval '3 days')`,
	} {
		if _, err := server.Database.Conn.Exec(query, user.ID, mac); err != nil {
			t.Fatalf("%.80s = %v", query, err)
		}
	}
	report, err := worker.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if report.ExchangesExpired != 1 || report.AutomationRunsClosed != 1 || report.QuestionsTimedOut != 1 || report.LostRunsEnded != 1 {
		t.Fatalf("the minute's work = %+v", report)
	}
	for table, want := range map[string]string{"owner_bot_exchanges": "expired", "owner_bot_automation_runs": "failed", "owner_bot_questions": "timed_out", "owner_runs": "failed"} {
		var state string
		if err := server.Database.Conn.QueryRow(`SELECT state FROM `+table+` WHERE owner_user_id=$1`, user.ID).Scan(&state); err != nil || state != want {
			t.Errorf("%s is %s, %v, want %s", table, state, err, want)
		}
	}
}

func TestTheWorkersStopWhenTheServerStops(t *testing.T) {
	server := startedServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	startWorkers(ctx, WorkerFunc(func(context.Context) { close(started) }))
	<-started
	var running sync.WaitGroup
	for _, worker := range []Worker{
		WorkerFunc(func(ctx context.Context) { runLifecycleQueues(ctx, server) }),
		WorkerFunc(func(ctx context.Context) { runRetention(ctx, server) }),
	} {
		running.Add(1)
		go func() {
			defer running.Done()
			worker.Run(ctx)
		}()
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the workers kept running after the server stopped")
	}
}

func TestTheMetricsScrapeReportsTheDatabaseAndRealtimeGauges(t *testing.T) {
	server := startedServer(t)
	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	request.Header.Set("Authorization", "Bearer worker-metrics-token")
	recorder := httptest.NewRecorder()
	server.Router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("scrape = %d", recorder.Code)
	}
	for _, gauge := range []string{"misty_db_connections_open", "misty_db_connections_max", "misty_active_users",
		"misty_upload_reservations_active", "misty_realtime_viewed_spaces", "misty_db_pool_wait_seconds"} {
		if !strings.Contains(recorder.Body.String(), gauge) {
			t.Errorf("the scrape has no %s", gauge)
		}
	}
}

func TestOwnedLifecycleQueuesPreventConcurrentExecution(t *testing.T) {
	server := startedServer(t)
	for _, key := range []string{"account-deletion", "sign-in-keys"} {
		t.Run(key, func(t *testing.T) {
			held := make(chan struct{})
			release := make(chan struct{})
			ownerDone := make(chan error, 1)
			go func() {
				_, err := server.Database.WithSessionOwnership(context.Background(), key, func(context.Context) error {
					close(held)
					<-release
					return nil
				})
				ownerDone <- err
			}()
			<-held

			ran := false
			work := ownedQueueWork(server, key, func(context.Context) (int, error) {
				ran = true
				return 1, nil
			})
			count, err := work(context.Background())
			if err != nil || count != 0 || ran {
				close(release)
				<-ownerDone
				t.Fatalf("while locked: count=%d err=%v ran=%v, want 0/nil/false", count, err, ran)
			}

			close(release)
			if err := <-ownerDone; err != nil {
				t.Fatal(err)
			}
			count, err = work(context.Background())
			if err != nil || count != 1 || !ran {
				t.Fatalf("after unlock: count=%d err=%v ran=%v, want 1/nil/true", count, err, ran)
			}
		})
	}
}

func TestReadyAndLivezEndpointsAgainstRealPostgres(t *testing.T) {
	server := startedServer(t)
	if err := server.StartRealtime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Realtime.Close() })

	for _, path := range []string{"/livez", "/v1/livez", "/ready", "/v1/ready"} {
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", path, rec.Code, rec.Body.String())
		}
	}

	server.HealthMonitor.MarkDraining()
	for _, path := range []string{"/ready", "/v1/ready"} {
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"draining"`) {
			t.Fatalf("GET %s while draining = %d %s, want 503 draining", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/livez", "/v1/livez"} {
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s while draining = %d %s, want 200", path, rec.Code, rec.Body.String())
		}
	}
}
