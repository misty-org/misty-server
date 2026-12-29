package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	healthCacheTTL = 15 * time.Second
	readyCacheTTL  = 2 * time.Second
)

type HealthCheck struct {
	Status     string `json:"status"`
	Mode       string `json:"mode"`
	Critical   bool   `json:"critical"`
	Message    string `json:"message,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

type ReadySnapshot struct {
	Status string                 `json:"status"`
	Checks map[string]HealthCheck `json:"checks,omitempty"`
}

type HealthSnapshot struct {
	Status         string                 `json:"status"`
	Version        string                 `json:"version"`
	Environment    string                 `json:"environment"`
	ReleaseChannel string                 `json:"release_channel"`
	GeneratedAt    time.Time              `json:"generated_at"`
	UptimeSeconds  int64                  `json:"uptime_seconds"`
	Checks         map[string]HealthCheck `json:"checks"`
	CollabURL      string                 `json:"collab_url"`
}

type HealthMonitor struct {
	server         *Server
	startedAt      time.Time
	draining       atomic.Bool
	mu             sync.Mutex
	cached         HealthSnapshot
	status         int
	expiresAt      time.Time
	readyMu        sync.Mutex
	readyCached    ReadySnapshot
	readyStatus    int
	readyExpiresAt time.Time
}

func NewHealthMonitor(server *Server) *HealthMonitor {
	return &HealthMonitor{server: server, startedAt: time.Now().UTC()}
}

func (monitor *HealthMonitor) Version() string {
	version := strings.TrimSpace(serverVersion)
	if version == "" {
		return "development"
	}
	return version
}

func (monitor *HealthMonitor) StartedAt() time.Time {
	if monitor == nil || monitor.startedAt.IsZero() {
		return time.Now().UTC()
	}
	return monitor.startedAt
}

func (monitor *HealthMonitor) MarkDraining() {
	if monitor != nil {
		monitor.draining.Store(true)
	}
}

func (monitor *HealthMonitor) Draining() bool {
	return monitor != nil && monitor.draining.Load()
}

func (monitor *HealthMonitor) drainingFlag() *atomic.Bool {
	if monitor == nil {
		return nil
	}
	return &monitor.draining
}

func (monitor *HealthMonitor) LivezHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
	}
}

func (monitor *HealthMonitor) ReadyHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if monitor.Draining() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("{\"status\":\"draining\"}\n"))
			return
		}
		snapshot, status := monitor.readySnapshot(r.Context())
		if monitor.Draining() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("{\"status\":\"draining\"}\n"))
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(snapshot)
	}
}

func (monitor *HealthMonitor) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		snapshot, status := monitor.snapshot(r.Context())
		snapshot.CollabURL = CollabURL()
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(snapshot)
	}
}

func (monitor *HealthMonitor) readySnapshot(parent context.Context) (ReadySnapshot, int) {
	monitor.readyMu.Lock()
	defer monitor.readyMu.Unlock()
	if time.Now().UTC().Before(monitor.readyExpiresAt) {
		return monitor.readyCached, monitor.readyStatus
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	monitor.readyCached, monitor.readyStatus = monitor.evaluateReady(ctx)
	monitor.readyExpiresAt = time.Now().UTC().Add(readyCacheTTL)
	return monitor.readyCached, monitor.readyStatus
}

func (monitor *HealthMonitor) evaluateReady(ctx context.Context) (ReadySnapshot, int) {
	checks := map[string]HealthCheck{
		"database": monitor.databaseCheck(ctx),
		"realtime": monitor.realtimeCheck(ctx),
	}
	overall, status := SummarizeHealth(checks)
	return ReadySnapshot{Status: overall, Checks: checks}, status
}

func (monitor *HealthMonitor) databaseCheck(ctx context.Context) HealthCheck {
	return activeHealthCheck(ctx, true, func(ctx context.Context) error {
		if monitor.server == nil || monitor.server.Database == nil || monitor.server.Database.Conn == nil {
			return errors.New("database is not started")
		}
		return monitor.server.Database.Conn.PingContext(ctx)
	})
}

func (monitor *HealthMonitor) realtimeCheck(ctx context.Context) HealthCheck {
	return activeHealthCheck(ctx, true, func(context.Context) error {
		if monitor.server == nil || monitor.server.Realtime == nil {
			return errors.New("realtime is unavailable")
		}
		return monitor.server.Realtime.Health()
	})
}

func (monitor *HealthMonitor) snapshot(parent context.Context) (HealthSnapshot, int) {
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	if time.Now().UTC().Before(monitor.expiresAt) {
		return monitor.cached, monitor.status
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	monitor.cached, monitor.status = monitor.evaluate(ctx)
	monitor.expiresAt = time.Now().UTC().Add(healthCacheTTL)
	return monitor.cached, monitor.status
}

func (monitor *HealthMonitor) evaluate(ctx context.Context) (HealthSnapshot, int) {
	now := time.Now().UTC()
	checks := map[string]HealthCheck{}
	checks["database"] = monitor.databaseCheck(ctx)
	checks["library_storage"] = activeHealthCheck(ctx, true, func(ctx context.Context) error {
		if monitor.server == nil || monitor.server.LibraryStore == nil {
			return errors.New("Library storage is unavailable")
		}
		return monitor.server.LibraryStore.Health(ctx)
	})
	checks["realtime"] = monitor.realtimeCheck(ctx)

	checks["public_api"] = PublicAPIConfigurationCheck()

	overall, status := SummarizeHealth(checks)
	version := strings.TrimSpace(serverVersion)
	if version == "" {
		version = "development"
	}
	environment := strings.TrimSpace(config.Getenv("MISTY_ENVIRONMENT"))
	return HealthSnapshot{
		Status: overall, Version: version, Environment: environment,
		ReleaseChannel: environment, GeneratedAt: now,
		UptimeSeconds: int64(now.Sub(monitor.startedAt).Seconds()), Checks: checks,
	}, status
}

func activeHealthCheck(ctx context.Context, critical bool, check func(context.Context) error) HealthCheck {
	started := time.Now()
	result := HealthCheck{Status: "ok", Mode: "active", Critical: critical}
	if err := check(ctx); err != nil {
		result.Status = "unavailable"
		result.Message = "dependency check failed"
	}
	result.DurationMS = time.Since(started).Milliseconds()
	return result
}

func PublicAPIConfigurationCheck() HealthCheck {
	result := HealthCheck{Status: "ready", Mode: "configuration", Critical: false}
	value := strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL"))
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		result.Status, result.Message = "unconfigured", "configuration incomplete"
		return result
	}
	if strings.EqualFold(strings.TrimSpace(config.Getenv("MISTY_ENVIRONMENT")), "production") && parsed.Scheme != "https" {
		result.Status, result.Message = "degraded", "production API base must use HTTPS"
	}
	return result
}

func SummarizeHealth(checks map[string]HealthCheck) (string, int) {
	overall := "ok"
	for _, check := range checks {
		if check.Critical && check.Status != "ok" {
			return "unavailable", http.StatusServiceUnavailable
		}
		if check.Status != "ok" && check.Status != "ready" && check.Status != "disabled" {
			overall = "degraded"
		}
	}
	return overall, http.StatusOK
}
