package testkit

import (
	"crypto/sha256"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

func testKey(purpose string) string {
	sum := sha256.Sum256([]byte("misty-server-tests/" + purpose))
	return base64.StdEncoding.EncodeToString(sum[:])
}

var testSettings = [][2]string{
	{"MISTY_URL", "api.misty.test"},
	{"MISTY_OWNER_EMAIL", "owner@misty.test"},
	{"MISTY_OPEN_SIGNUP", "off"},
	{"MISTY_EMAIL", "off"},
	{"MISTY_SIGNUP_LIMITS", "{}"},
	{"MISTY_SPACE_LEVELS", "unlimited"},
	{"MISTY_MIN_APP_VERSION", "0.0.0"},
	{"MISTY_PORT", "8080"},
	{"GOOGLE_CLIENT_ID", "misty-test-client"},
	{"GOOGLE_CLIENT_SECRET", "misty-test-secret"},
	{"MISTY_ENVIRONMENT", "development"},
	{"DB_HOST", "localhost"},
	{"DB_PORT", "5432"},
	{"DB_USER", "misty_app"},
	{"DB_PASSWORD", "misty"},
	{"DB_NAME", "misty_server"},
	{"MISTY_PUBLIC_API_URL", "https://api.misty.test/v1"},
	{"R2_ENDPOINT", "https://r2.misty.test"},
	{"R2_BUCKET", "misty-space-drive"},
	{"R2_ACCESS_KEY", "misty-test-access"},
	{"R2_SECRET_KEY", "misty-test-secret"},
	{"LIVEKIT_URL", "wss://api.misty.test/v1/calls"},
	{"LIVEKIT_API_KEY", "misty"},
	{"LIVEKIT_API_SECRET", "misty-test-livekit-secret"},
	{"LIVEKIT_ADMIN_URL", "http://127.0.0.1:9"},
	{"SPACE_LINK_ENCRYPTION_KEY", testKey("space-link-encryption")},
	{"MISTY_AUTH_SIGNING_KEY", testKey("auth-signing")},
	{"MISTY_OPERATOR_TOKEN", "misty_op_test"},
	{"MISTY_METRICS_TOKEN", "misty-test-metrics"},
	{"MISTY_PUSH_APPLE", ""},
	{"MISTY_PUSH_VAPID_KEY", derivedTestKey("MISTY_PUSH_VAPID_KEY")},
	{"MISTY_PUSH_SIGNING_KEY", derivedTestKey("MISTY_PUSH_SIGNING_KEY")},
}

var outsideSettings = []string{"MISTY_EMAIL_FROM", "MAILJET_API_KEY", "MAILJET_SECRET_KEY",
	"MISTY_PUSH_RELAY_URL", "APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY"}

func derivedTestKey(name string) string {
	key, ok := serverenv.Lookup(name)
	if !ok {
		panic("unknown key " + name)
	}
	sum := sha256.Sum256([]byte("misty-server-tests/" + key.Purpose))
	value, err := key.Value(sum[:], 1)
	if err != nil {
		panic(err)
	}
	return value
}

func init() {
	for _, setting := range testSettings {
		if !strings.HasPrefix(setting[0], "DB_") {
			_ = os.Unsetenv(setting[0])
		}
	}
	for _, name := range outsideSettings {
		_ = os.Unsetenv(name)
	}
}

func TestSetting(name string) string {
	for _, setting := range testSettings {
		if setting[0] == name {
			return setting[1]
		}
	}
	return ""
}

func ApplySettings(t testing.TB) {
	t.Helper()
	for _, setting := range testSettings {
		if config.Getenv(setting[0]) == "" {
			t.Setenv(setting[0], setting[1])
		}
	}
}
