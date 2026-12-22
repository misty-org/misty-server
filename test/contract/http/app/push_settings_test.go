package app

import (
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func TestPushSettingsRefuseToStartWhenIncomplete(t *testing.T) {
	applyProductionSettings(t)
	if err := ValidateSettings(); err != nil {
		t.Fatalf("off = %v", err)
	}
	for _, name := range []string{"APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY"} {
		t.Setenv(name, "set")
		if err := ValidateSettings(); err == nil {
			t.Errorf("partial APNs with %s = nil", name)
		}
		t.Setenv(name, "")
	}
	t.Setenv("MISTY_PUSH_VAPID_KEY", "configured")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "MISTY_PUSH_VAPID_KEY") {
		t.Fatalf("a VAPID key that is not P-256 = %v", err)
	}
}
