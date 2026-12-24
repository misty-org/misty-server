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
	for _, want := range []string{"library-expired", "space-data", "device-sign-in", "file-transfer-routes", "reports", "deleted-spaces", "library-objects"} {
		if !names[want] {
			t.Errorf("retention has no %s task", want)
		}
	}
	if err := runRetentionPass(context.Background(), tasks); err != nil {
		t.Fatal(err)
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
