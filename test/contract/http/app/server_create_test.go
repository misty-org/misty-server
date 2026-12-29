package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func TestIsLocalhostHostname(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		{host: "localhost", want: true},
		{host: "127.0.0.1", want: true},
		{host: "::1", want: true},
		{host: " example.com ", want: false},
	}

	for _, tt := range tests {
		if got := IsLocalhostHostname(tt.host); got != tt.want {
			t.Fatalf("isLocalhostHostname(%q) = %v, want %v", tt.host, got, tt.want)
		}
	}
}

func TestStripeWebhookIsNotMounted(t *testing.T) {
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/stripe/webhook", "/v1/stripe/webhook"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("retired route %s: %d", path, rec.Code)
		}
	}
}

func TestCreateServerAndMountHandlers(t *testing.T) {
	server := newServer(t)
	if server.Router == nil || server.Database == nil {
		t.Fatalf("server not fully initialized: %#v", server)
	}

	if err := server.MountHandlers(); err != nil {
		t.Fatalf("MountHandlers() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/login", nil)
	req.Header.Set("X-Misty-CSRF", "1")
	req.Header.Set("Origin", "tauri://localhost")
	rec := httptest.NewRecorder()
	server.Router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /v1/login status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestCreateServerRequiresTheLibraryBucket(t *testing.T) {
	applyProductionSettings(t)
	for _, key := range []string{"R2_ENDPOINT", "R2_BUCKET", "R2_ACCESS_KEY", "R2_SECRET_KEY"} {
		t.Setenv(key, "")
	}
	if _, err := CreateServer(); err == nil || !strings.Contains(err.Error(), "R2_ENDPOINT") {
		t.Fatalf("CreateServer() error = %v, want missing Library storage rejection", err)
	}
	if _, err := LibraryStoreFromEnv(); err == nil {
		t.Fatal("a Library store opened without R2")
	}
}

func TestEverySettingIsRequired(t *testing.T) {
	applyProductionSettings(t)
	if err := ValidateSettings(); err != nil {
		t.Fatalf("a complete configuration = %v", err)
	}
	for name, value := range productionSettings() {
		if value == "" || name == "MISTY_OWNER_EMAIL" {
			continue
		}
		t.Setenv(name, "")
		if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("without %s = %v", name, err)
		}
		t.Setenv(name, value)
	}
	// Owner email and Google OAuth are both optional when omitted cleanly.
	t.Setenv("MISTY_OWNER_EMAIL", "")
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	if err := ValidateSettings(); err != nil {
		t.Fatalf("without owner email and Google sign-in = %v", err)
	}
	// Half-configured Google sign-in is refused even in development.
	t.Setenv("MISTY_ENVIRONMENT", "development")
	t.Setenv("GOOGLE_CLIENT_SECRET", "secret")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") {
		t.Fatalf("development with half-configured Google sign-in = %v", err)
	}
}

func TestSettingsTakeOnlyTheirOwnValues(t *testing.T) {
	applyProductionSettings(t)
	for name, values := range map[string][]string{
		"MISTY_ENVIRONMENT":     {"staging", "Production"},
		"MISTY_OPEN_SIGNUP":     {"1", "true", "yes"},
		"MISTY_EMAIL":           {"1", "maybe"},
		"MISTY_OWNER_EMAIL":     {"owner", "Owner <owner@example.com>"},
		"MISTY_SIGNUP_LIMITS":   {"none", `{"storage":1}`},
		"MISTY_SPACE_LEVELS":    {"none", `{"thresholds":[0],"levels":[{},{}]}`},
		"MISTY_MIN_APP_VERSION": {"latest", "1.0"},
		"MISTY_PORT":            {"0", "http", "70000"},
		"LIVEKIT_ADMIN_URL":     {"livekit"},
		"DB_MAX_OPEN_CONNS":     {"4", "201", "many"},
		"DB_MAX_IDLE_CONNS":     {"-1", "many"},
		"MISTY_INTERNAL_URL":    {"http://8.8.8.8:8080", "http://169.254.169.254", "ws://127.0.0.1:8080"},
	} {
		for _, value := range values {
			t.Setenv(name, value)
			if err := ValidateSettings(); err == nil {
				t.Fatalf("%s=%q was taken", name, value)
			}
		}
		t.Setenv(name, productionSettings()[name])
	}
}

func TestEmailSettingsFollowMistyEmail(t *testing.T) {
	applyProductionSettings(t)
	t.Setenv("MISTY_EMAIL_FROM", "hello@example.com")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "MISTY_EMAIL_FROM") {
		t.Fatalf("a sender while email is off = %v", err)
	}
	t.Setenv("MISTY_EMAIL", "on")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "MAILJET_API_KEY") {
		t.Fatalf("email on without Mailjet = %v", err)
	}
	t.Setenv("MAILJET_API_KEY", "key")
	t.Setenv("MAILJET_SECRET_KEY", "secret")
	if err := ValidateSettings(); err != nil {
		t.Fatalf("email on = %v", err)
	}
	t.Setenv("MISTY_EMAIL_FROM", "")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "MISTY_EMAIL_FROM") {
		t.Fatalf("email on without a sender = %v", err)
	}
}

func TestSettingsRefuseServerModelKeys(t *testing.T) {
	applyProductionSettings(t)
	for _, name := range []string{"OPENAI_API_KEY", "AI_GATEWAY_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY", "SONIOX_API_KEY",
		"MISTY_AGENT_MODEL", "MISTY_AGENT_RUNTIME_URL"} {
		t.Setenv(name, "configured")
		if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("with %s = %v", name, err)
		}
		t.Setenv(name, "")
	}
}

func TestProductionNeedsAnHTTPSPublicURLUnderV1(t *testing.T) {
	applyProductionSettings(t)
	t.Setenv("MISTY_PUBLIC_API_URL", "http://api.example.com/v1")
	if err := ValidateSettings(); err == nil {
		t.Fatal("production accepted an http public URL")
	}
	for _, value := range []string{"https://api.example.com", "https://api.example.com/", "https://api.example.com/api", "https://api.example.com/v1/extra"} {
		t.Setenv("MISTY_PUBLIC_API_URL", value)
		if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "/v1") {
			t.Fatalf("MISTY_PUBLIC_API_URL=%s = %v", value, err)
		}
	}
	for _, value := range []string{"https://api.example.com/v1", "https://api.example.com/v1/", "https://example.com/misty/v1"} {
		t.Setenv("MISTY_PUBLIC_API_URL", value)
		if err := ValidateSettings(); err != nil {
			t.Fatalf("MISTY_PUBLIC_API_URL=%s = %v", value, err)
		}
	}
}
