package db

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func TestSpaceMaxMembersIsFifteen(t *testing.T) {
	if maxSpaceMembers != 15 {
		t.Fatalf("maxSpaceMembers = %d, want 15", maxSpaceMembers)
	}
}

func TestAccountPurgeTablesIncludeAllOwnerTablesAndDropLegacyMemory(t *testing.T) {
	seen := map[string]bool{}
	for _, entry := range accountPurgeTables {
		seen[entry.Table+"."+entry.Column] = true
		if entry.Table == "owner_memory_items" || entry.Table == "space_memory_publications" {
			t.Fatalf("legacy dropped table %s still present in accountPurgeTables", entry.Table)
		}
	}
	required := []string{
		"memory_file_versions.owner_user_id",
		"memory_files.owner_user_id",
		"owner_bot_group_messages.owner_user_id",
		"owner_bot_groups.owner_user_id",
		"owner_bot_exchanges.owner_user_id",
		"owner_bot_automation_runs.owner_user_id",
		"owner_bot_automations.owner_user_id",
		"owner_calendar_changes.owner_user_id",
		"owner_calendar_events.owner_user_id",
		"owner_calendar_settings.owner_user_id",
		"owner_bot_audit_log.owner_user_id",
		"owner_pages.owner_user_id",
		"owner_bot_usage_daily.owner_user_id",
		"owner_bot_questions.owner_user_id",
		"owner_run_passes.owner_user_id",
		"owner_run_requests.owner_user_id",
		"owner_bot_jobs.owner_user_id",
		"owner_bot_card_versions.owner_user_id",
		"owner_bots.owner_user_id",
		"owner_bot_mentions.owner_user_id",
		"account_bot_controls.user_id",
		"account_recovery_requests.user_id",
		"account_device_revocations.user_id",
		"account_device_confirmations.user_id",
		"account_devices.user_id",
		"device_presence.user_id",
		"user_work_sync.user_id",
		"user_status.user_id",
		"user_blocks.blocker_id",
		"user_blocks.blocked_id",
		"invite_codes.user_id",
		"web_handoff_codes.user_id",
		"space_boosts.user_id",
	}
	for _, want := range required {
		if !seen[want] {
			t.Errorf("accountPurgeTables missing %s", want)
		}
	}
}

func TestValidateDeviceCapabilitiesRejectsWorkspacePaths(t *testing.T) {
	good := DeviceCapabilities{
		CLIs:               []DeviceCLICapability{{ID: "claude", Installed: true, SignedIn: true, Version: "1.2.3"}},
		WorkspaceIDs:       []string{"ws_abc123", "ws_def456"},
		BrowserAvailable:   true,
		CommandLockSupport: true,
		BiometricStepUp:    true,
		MistyVersion:       "0.9.0",
		SupportedOps:       []string{"bot.job", "workspace.files.list"},
	}
	if _, err := ValidateDeviceCapabilities(good); err != nil {
		t.Fatalf("ValidateDeviceCapabilities(good) = %v", err)
	}

	for _, badWS := range []string{"/Users/alice/repo", `C:\Users\alice\repo`, "ws:secret", "../escape"} {
		bad := good
		bad.WorkspaceIDs = []string{badWS}
		if _, err := ValidateDeviceCapabilities(bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("ValidateDeviceCapabilities(%q) = %v, want ErrSpaceInvalid", badWS, err)
		}
	}
}

func TestDeviceConfirmCodeAndNamedKeyValidation(t *testing.T) {
	code, hash, err := GenerateDeviceConfirmCode()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 9 || code[4] != '-' {
		t.Fatalf("unexpected short code format %q", code)
	}
	if HashDeviceConfirmCode(code) != hash {
		t.Fatal("HashDeviceConfirmCode mismatch")
	}
	// Normalization strips hyphens/spaces and ignores case.
	if HashDeviceConfirmCode(" "+code[:4]+" "+code[5:]+" ") != hash {
		t.Fatal("HashDeviceConfirmCode did not normalize whitespace/hyphens")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jkt := security.Thumbprint(&key.PublicKey)
	jwkBytes, err := json.Marshal(security.PublicJWK(&key.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	gotJKT, gotJWK, err := validateDeviceNamedKey(jkt, jwkBytes, true)
	if err != nil || gotJKT != jkt || len(gotJWK) == 0 {
		t.Fatalf("validateDeviceNamedKey valid = (%q, %s, %v)", gotJKT, string(gotJWK), err)
	}

	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherJKT := security.Thumbprint(&otherKey.PublicKey)
	if _, _, err := validateDeviceNamedKey(otherJKT, jwkBytes, true); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("validateDeviceNamedKey mismatched JKT = %v, want ErrSpaceInvalid", err)
	}

	payload := DeviceConfirmSignPayload("dc_1234567890123456", "dev_00000001-0000-4000-8000-000000000000", jkt, otherJKT)
	signed, err := security.SignRecord(key, security.DomainDeviceConfirm, payload, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := security.VerifySignedRecord(signed, security.DomainDeviceConfirm, payload, jkt)
	if err != nil || rec.JKT != jkt {
		t.Fatalf("VerifySignedRecord confirm = (%+v, %v)", rec, err)
	}
}
