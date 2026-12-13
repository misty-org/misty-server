package app

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
)

func newServer(t *testing.T) *Server {
	t.Helper()
	testkit.ApplySettings(t)
	server, err := CreateServerWithStore(api.NewMemoryLibraryObjectStore())
	if err != nil {
		t.Fatalf("CreateServerWithStore() error = %v", err)
	}
	return server
}

func productionSettings() map[string]string {
	return map[string]string{
		"MISTY_ENVIRONMENT":         "production",
		"MISTY_URL":                 "api.example.com",
		"MISTY_OWNER_EMAIL":         "owner@example.com",
		"MISTY_OPEN_SIGNUP":         "off",
		"MISTY_EMAIL":               "off",
		"MISTY_EMAIL_FROM":          "",
		"MAILJET_API_KEY":           "",
		"MAILJET_SECRET_KEY":        "",
		"MISTY_SIGNUP_LIMITS":       "unlimited",
		"MISTY_SPACE_LEVELS":        "unlimited",
		"MISTY_MIN_APP_VERSION":     "0.1.0",
		"MISTY_PORT":                "8080",
		"GOOGLE_CLIENT_ID":          "configured",
		"GOOGLE_CLIENT_SECRET":      "configured",
		"DB_HOST":                   "database.internal",
		"DB_PORT":                   "5432",
		"DB_USER":                   "misty",
		"DB_PASSWORD":               "password",
		"DB_NAME":                   "misty",
		"MISTY_PUBLIC_API_URL":      "https://api.example.com/v1",
		"R2_ENDPOINT":               "https://account.r2.cloudflarestorage.com",
		"R2_BUCKET":                 "misty-production",
		"R2_ACCESS_KEY":             "configured",
		"R2_SECRET_KEY":             "configured",
		"LIVEKIT_URL":               "wss://api.example.com/v1/calls",
		"LIVEKIT_API_KEY":           "misty",
		"LIVEKIT_API_SECRET":        "configured",
		"LIVEKIT_ADMIN_URL":         "http://livekit:7880",
		"SPACE_LINK_ENCRYPTION_KEY": "configured",
		"MISTY_AUTH_SIGNING_KEY":    "configured",
		"MISTY_OPERATOR_TOKEN":      "configured",
		"MISTY_METRICS_TOKEN":       "configured",
		"MISTY_PUSH_APPLE":          "",
		"MISTY_PUSH_VAPID_KEY":      "",
		"MISTY_PUSH_SIGNING_KEY":    "",
		"MISTY_PUSH_RELAY_URL":      "",
		"APNS_TEAM_ID":              "",
		"APNS_KEY_ID":               "",
		"APNS_BUNDLE_ID":            "",
		"APNS_PRIVATE_KEY":          "",
	}
}

func applyProductionSettings(t *testing.T) {
	t.Helper()
	for key, value := range productionSettings() {
		t.Setenv(key, value)
	}
}
