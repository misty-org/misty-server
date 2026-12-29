package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestGoogleSignInServiceIsOptionalWhenBothEmpty(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.misty.test/v1")

	svc, err := NewGoogleSignInService(nil)
	if err != nil {
		t.Fatalf("NewGoogleSignInService() with both empty = %v, want nil", err)
	}
	if svc.Enabled() {
		t.Fatal("Enabled() = true when Google OAuth is unconfigured, want false")
	}

	availRec := httptest.NewRecorder()
	svc.Available().ServeHTTP(availRec, httptest.NewRequest(http.MethodGet, "/v1/auth/google", nil))
	if availRec.Code != http.StatusOK || !strings.Contains(availRec.Body.String(), `"enabled":false`) {
		t.Fatalf("Available() = %d %s, want 200 enabled=false", availRec.Code, availRec.Body.String())
	}

	beginRec := httptest.NewRecorder()
	svc.Begin().ServeHTTP(beginRec, httptest.NewRequest(http.MethodPost, "/v1/auth/google", strings.NewReader(`{}`)))
	if beginRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("Begin() when disabled = %d, want 503", beginRec.Code)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "only-id.apps.googleusercontent.com")
	if _, err := NewGoogleSignInService(nil); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_SECRET") {
		t.Fatalf("only GOOGLE_CLIENT_ID set: err = %v, want GOOGLE_CLIENT_SECRET error", err)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "only-secret")
	if _, err := NewGoogleSignInService(nil); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") {
		t.Fatalf("only GOOGLE_CLIENT_SECRET set: err = %v, want GOOGLE_CLIENT_ID error", err)
	}
}

func TestRedeemOwnerCodeValidatesInputBeforeDatabaseAccess(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"unknown field", `{"code":"ABCD-EFGH-JKLM-NPQR","username":"owner","email":"owner@example.com","password":"correct horse!","extra":1}`, http.StatusBadRequest},
		{"missing code", `{"code":"   ","username":"owner","email":"owner@example.com","password":"correct horse!"}`, http.StatusBadRequest},
		{"invalid email", `{"code":"ABCD-EFGH-JKLM-NPQR","username":"owner","email":"not-an-email","password":"correct horse!"}`, http.StatusBadRequest},
		{"invalid username", `{"code":"ABCD-EFGH-JKLM-NPQR","username":"bad-name","email":"owner@example.com","password":"correct horse!"}`, http.StatusBadRequest},
		{"weak password", `{"code":"ABCD-EFGH-JKLM-NPQR","username":"owner","email":"owner@example.com","password":"short"}`, http.StatusBadRequest},
	}
	handler := RedeemOwnerCode(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/owner-code", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestOwnerEndpointsRefuseRunPass(t *testing.T) {
	rpCtx := WithRunPassContext(context.Background(), &RunPassContext{
		Run:         &db.OwnerRun{ID: "run_1", OwnerUserID: "usr_1"},
		OwnerUserID: "usr_1",
	})

	claimReq := httptest.NewRequest(http.MethodPost, "/v1/me/owner-code", strings.NewReader(`{"code":"ABCD-EFGH-JKLM-NPQR"}`)).WithContext(rpCtx)
	claimRec := httptest.NewRecorder()
	ClaimOwnerCode(nil).ServeHTTP(claimRec, claimReq)
	if claimRec.Code != http.StatusForbidden || !strings.Contains(claimRec.Body.String(), "run_pass_forbidden") {
		t.Fatalf("ClaimOwnerCode with run pass = %d %s, want 403 run_pass_forbidden", claimRec.Code, claimRec.Body.String())
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/v1/server/status", nil).WithContext(rpCtx)
	statusRec := httptest.NewRecorder()
	NewServerStatusService(ServerStatusDeps{}).Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusForbidden || !strings.Contains(statusRec.Body.String(), "run_pass_forbidden") {
		t.Fatalf("ServerStatus with run pass = %d %s, want 403 run_pass_forbidden", statusRec.Code, statusRec.Body.String())
	}
}

func TestServerStatusVersionAndAlertHelpers(t *testing.T) {
	if !isNewerServerVersion("v1.0.0", "v1.0.1") {
		t.Fatal("expected v1.0.1 > v1.0.0")
	}
	if !isNewerServerVersion("v1.2.9", "v1.10.0") {
		t.Fatal("expected v1.10.0 > v1.2.9")
	}
	if isNewerServerVersion("v1.2.0", "v1.2.0") || isNewerServerVersion("v1.3.0", "v1.2.0") {
		t.Fatal("same or older version must not report available")
	}
	if isNewerServerVersion("development", "v1.0.0") {
		t.Fatal("development build must not claim release update available")
	}
	if !isNewerServerVersion("0123456789abcdef0123456789abcdef01234567", "v1.0.0") {
		t.Fatal("commit SHA should detect published release tag")
	}
	if isValidReleaseTag("v1.2.3; rm -rf /") || !isValidReleaseTag("v1.2.3") {
		t.Fatal("release tag validation failed")
	}
	if got := parseBackupAlertTime("The newest backup is from Sun, 27 Dec 2026 03:00:00 UTC. Check docker compose logs backups."); got != "2026-12-27T03:00:00Z" {
		t.Fatalf("parseBackupAlertTime() = %q, want 2026-12-27T03:00:00Z", got)
	}
}

func TestServerStatusSnapshotProbesAndUpdateCache(t *testing.T) {
	var releaseCalls atomic.Int32
	releaseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releaseCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "v1.2.0"})
	}))
	defer releaseSrv.Close()

	livekitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer livekitSrv.Close()

	tunnelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tunnelSrv.Close()

	t.Setenv("MISTY_ENVIRONMENT", "production")
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.misty.test/v1")
	t.Setenv("MISTY_EMAIL", "off")
	t.Setenv("LIVEKIT_URL", "wss://api.misty.test/v1/calls")
	t.Setenv("LIVEKIT_API_KEY", "misty")
	t.Setenv("LIVEKIT_API_SECRET", "secret")
	t.Setenv("LIVEKIT_ADMIN_URL", livekitSrv.URL)

	started := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	svc := NewServerStatusService(ServerStatusDeps{
		LibraryStore: NewMemoryLibraryObjectStore(),
		Version:      func() string { return "v1.1.0" },
		StartedAt:    started,
		UpdateURL:    releaseSrv.URL,
		TunnelURL:    tunnelSrv.URL,
		SecretsDir:   t.TempDir(),
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/server/status", nil)
	snap := svc.Snapshot(context.Background(), req)
	if snap.Version != "v1.1.0" || snap.StartedAt != "2026-12-27T01:00:00Z" {
		t.Fatalf("version/started = %q / %q", snap.Version, snap.StartedAt)
	}
	if len(snap.Health) != 5 {
		t.Fatalf("health len = %d, want 5: %+v", len(snap.Health), snap.Health)
	}
	wantIDs := []string{"database", "storage", "tunnel", "calls", "email"}
	for i, want := range wantIDs {
		if snap.Health[i].ID != want {
			t.Fatalf("health[%d].ID = %q, want %q", i, snap.Health[i].ID, want)
		}
	}
	if snap.Health[0].OK {
		t.Fatal("database without conn should report ok=false")
	}
	for _, idx := range []int{1, 2, 3, 4} {
		if !snap.Health[idx].OK {
			t.Fatalf("health[%s] = %+v, want ok=true", snap.Health[idx].ID, snap.Health[idx])
		}
	}
	if snap.Health[4].Detail != "Off" {
		t.Fatalf("email off detail = %q, want Off", snap.Health[4].Detail)
	}
	if snap.Update.Latest != "v1.2.0" || !snap.Update.Available || snap.Update.CheckedAt == "" {
		t.Fatalf("update = %+v, want v1.2.0 available", snap.Update)
	}

	// Second call hits the update cache without another HTTP call.
	_ = svc.Snapshot(context.Background(), req)
	if got := releaseCalls.Load(); got != 1 {
		t.Fatalf("release endpoint called %d times, want 1 (cached)", got)
	}
}
