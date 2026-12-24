package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func TestLivezAndReadyDrainingBehavior(t *testing.T) {
	server := &Server{Database: &db.Database{}, LibraryStore: api.NewMemoryLibraryObjectStore()}
	monitor := NewHealthMonitor(server)

	// /livez is always fast 200 {"status":"ok"}
	liveRec := httptest.NewRecorder()
	monitor.LivezHandler().ServeHTTP(liveRec, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if liveRec.Code != http.StatusOK {
		t.Fatalf("GET /livez status = %d, want 200", liveRec.Code)
	}
	var liveBody map[string]string
	if err := json.Unmarshal(liveRec.Body.Bytes(), &liveBody); err != nil || liveBody["status"] != "ok" {
		t.Fatalf("GET /livez body = %s, want status=ok", liveRec.Body.String())
	}

	// /ready returns 503 when database/realtime are unavailable
	readyRec := httptest.NewRecorder()
	monitor.ReadyHandler().ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if readyRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /ready unavailable status = %d, want 503", readyRec.Code)
	}
	var readyBody ReadySnapshot
	if err := json.Unmarshal(readyRec.Body.Bytes(), &readyBody); err != nil || readyBody.Status != "unavailable" {
		t.Fatalf("GET /ready body = %s, want status=unavailable", readyRec.Body.String())
	}

	// Simulate cached healthy readiness, then flip draining: must IMMEDIATELY return 503 {"status":"draining"}
	monitor.readyMu.Lock()
	monitor.readyCached = ReadySnapshot{Status: "ok"}
	monitor.readyStatus = http.StatusOK
	monitor.readyExpiresAt = time.Now().UTC().Add(time.Minute)
	monitor.readyMu.Unlock()

	okRec := httptest.NewRecorder()
	monitor.ReadyHandler().ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/ready cached ok status = %d, want 200", okRec.Code)
	}

	monitor.MarkDraining()

	drainRec := httptest.NewRecorder()
	monitor.ReadyHandler().ServeHTTP(drainRec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if drainRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /ready draining status = %d, want 503", drainRec.Code)
	}
	var drainBody map[string]string
	if err := json.Unmarshal(drainRec.Body.Bytes(), &drainBody); err != nil || drainBody["status"] != "draining" {
		t.Fatalf("GET /ready draining body = %s, want status=draining", drainRec.Body.String())
	}

	// /livez remains 200 during graceful drain so kubelet does not SIGKILL mid-drain
	liveDrainRec := httptest.NewRecorder()
	monitor.LivezHandler().ServeHTTP(liveDrainRec, httptest.NewRequest(http.MethodGet, "/v1/livez", nil))
	if liveDrainRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/livez while draining status = %d, want 200", liveDrainRec.Code)
	}
}

func TestRunHTTPServerMarksDrainingImmediatelyOnSignal(t *testing.T) {
	httpSrv := NewHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	var draining atomic.Bool
	var drainingDuringBeforeShutdown atomic.Bool
	var workersStopped atomic.Bool
	signals := make(chan os.Signal, 1)

	done := make(chan error, 1)
	go func() {
		done <- runHTTPServerWithSignals(
			httpSrv,
			func() { workersStopped.Store(true) },
			&draining,
			func(context.Context) {
				drainingDuringBeforeShutdown.Store(draining.Load())
			},
			signals,
		)
	}()

	time.Sleep(50 * time.Millisecond)
	signals <- syscall.SIGTERM

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runHTTPServerWithSignals() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runHTTPServerWithSignals did not stop after SIGTERM")
	}

	if !draining.Load() {
		t.Fatal("draining flag was not set on SIGTERM")
	}
	if !drainingDuringBeforeShutdown.Load() {
		t.Fatal("draining flag was not already true when beforeShutdown ran")
	}
	if !workersStopped.Load() {
		t.Fatal("stopWorkers was not called")
	}
}
