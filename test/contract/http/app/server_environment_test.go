package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func TestCreateServerConfiguresTheSpaceLibrary(t *testing.T) {
	server := newServer(t)
	if server.Library == nil || server.LibraryStore == nil {
		t.Fatal("CreateServer() did not configure the Space Library")
	}
}

func TestAllowedCORSOriginsAreFixed(t *testing.T) {
	t.Setenv("MISTY_ENVIRONMENT", "production")
	if got := strings.Join(AllowedCORSOrigins(), ","); got != "tauri://localhost,http://tauri.localhost,https://tauri.localhost,https://mistysys.com" {
		t.Fatalf("production origins %s", got)
	}
	t.Setenv("MISTY_ENVIRONMENT", "development")
	if got := strings.Join(AllowedCORSOrigins(), ","); !strings.Contains(got, "http://localhost:5174") || !strings.Contains(got, "http://127.0.0.1:5173") {
		t.Fatalf("development origins %s", got)
	}
}

func TestAllowedCORSOriginAcceptsViteLoopbackPorts(t *testing.T) {
	for _, origin := range []string{"http://localhost:5174", "http://127.0.0.1:5222", "http://[::1]:5175"} {
		if !IsAllowedCORSOrigin(origin) {
			t.Fatalf("isAllowedCORSOrigin(%q) = false, want true", origin)
		}
	}
	for _, origin := range []string{"http://127.0.0.1:5223", "https://127.0.0.1:5174", "http://example.com:5174", "http://127.0.0.1:5174?spoofed=true"} {
		if IsAllowedCORSOrigin(origin) {
			t.Fatalf("isAllowedCORSOrigin(%q) = true, want false", origin)
		}
	}
}

func TestProductionCORSRejectsLoopbackOrigins(t *testing.T) {
	t.Setenv("MISTY_ENVIRONMENT", "production")
	for _, origin := range []string{"http://localhost:5173", "http://127.0.0.1:5173", "http://127.0.0.1:5200", "http://[::1]:5175"} {
		if IsAllowedCORSOrigin(origin) {
			t.Fatalf("production accepted credentialed origin %q", origin)
		}
	}
	if !IsAllowedCORSOrigin("tauri://localhost") {
		t.Fatal("production rejected the desktop app origin")
	}
}

func TestCORSAllowsAppOrigins(t *testing.T) {
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatalf("MountHandlers() error = %v", err)
	}

	for _, origin := range []string{
		"tauri://localhost",
		"http://127.0.0.1:5174",
		"https://mistysys.com",
	} {
		req := httptest.NewRequest(http.MethodOptions, "/api/login", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "content-type")
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("OPTIONS /api/login from %s status = %d, want %d", origin, rec.Code, http.StatusOK)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Fatalf("Access-Control-Allow-Origin = %q, want %s", got, origin)
		}
		if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
			t.Fatalf("Access-Control-Allow-Credentials = %q, want true", got)
		}
	}

	for i := 0; i < 121; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/cors-rate-limit-test", nil)
		req.Header.Set("Origin", "http://127.0.0.1:5173")
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)
		if i == 120 {
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("expected rate limit with retry delay: %d %v", rec.Code, rec.Header())
			}
			if !strings.Contains(strings.ToLower(strings.Join(rec.Header().Values("Access-Control-Expose-Headers"), ",")), "retry-after") {
				t.Fatalf("browser cannot read retry delay: %v", rec.Header())
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5173" {
				t.Fatal("rate limit lost allowed origin")
			}
		}
	}

	req := httptest.NewRequest(http.MethodOptions, "/api/spaces", nil)
	req.Header.Set("Origin", "http://127.0.0.1:5173")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "authorization,content-type,idempotency-key")
	rec := httptest.NewRecorder()
	server.Router.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:5173" {
		t.Fatalf("Space creation Access-Control-Allow-Origin = %q, want loopback origin", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(got), "idempotency-key") {
		t.Fatalf("Space creation Access-Control-Allow-Headers = %q, want Idempotency-Key", got)
	}

	req = httptest.NewRequest(http.MethodOptions, "/api/realtime/tickets", nil)
	req.Header.Set("Origin", "http://127.0.0.1:5222")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	rec = httptest.NewRecorder()
	server.Router.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:5222" {
		t.Fatalf("Realtime ticket Access-Control-Allow-Origin = %q, want highest desktop dev port", got)
	}
}
