package db

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/spaces"
)

func TestSocialParityMigrationsStructureAndRLS(t *testing.T) {
	dir := filepath.Join("migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	createTableRe := regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:public\.)?([a-z0-9_]+)`)
	seen := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "20281230") || !strings.HasSuffix(name, ".sql") {
			continue
		}
		// Only inspect the Social parity migrations.
		if name < "20281230120000_" || name >= "20281230350000_" {
			continue
		}
		seen = append(seen, name)
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sqlText := string(raw)
		if !strings.Contains(sqlText, "-- +goose Up") || !strings.Contains(sqlText, "-- +goose Down") {
			t.Errorf("%s missing goose Up/Down markers", name)
		}
		for _, match := range createTableRe.FindAllStringSubmatch(sqlText, -1) {
			table := match[1]
			if !strings.Contains(sqlText, "ENABLE ROW LEVEL SECURITY") || !strings.Contains(sqlText, "FORCE ROW LEVEL SECURITY") {
				t.Errorf("%s creates table %s without ENABLE + FORCE ROW LEVEL SECURITY", name, table)
			}
		}
	}
	if len(seen) != 23 {
		t.Fatalf("found %d Social parity migrations, want 23: %v", len(seen), seen)
	}
	if !slices.IsSorted(seen) {
		t.Errorf("Social parity migrations not sorted: %v", seen)
	}
}

func TestSocialParityAccountPurgeCoversNewUserTables(t *testing.T) {
	purged := map[string]bool{}
	for _, item := range accountPurgeTables {
		purged[item.Table+"."+item.Column] = true
	}
	wantPurged := []string{
		"user_notification_prefs.user_id",
		"user_space_sidebar_prefs.user_id",
		"space_scheduled_messages.user_id",
		"space_message_reminders.user_id",
		"user_saved_messages.user_id",
		"user_person_notes.owner_user_id",
		"user_person_notes.target_user_id",
		"user_emoji_favorites.user_id",
		"space_poll_votes.user_id",
		"space_calendar_event_rsvps.user_id",
		"space_bans.user_id",
		"space_thread_members.user_id",
	}
	for _, key := range wantPurged {
		if !purged[key] {
			t.Errorf("%s missing from accountPurgeTables", key)
		}
	}
	wantKept := []string{
		"space_polls.created_by_user_id",
		"space_calendar_events.created_by_user_id",
		"space_custom_emoji.created_by_user_id",
		"space_stickers.created_by_user_id",
	}
	for _, key := range wantKept {
		if _, ok := accountPurgeKept[key]; !ok {
			t.Errorf("%s missing from accountPurgeKept", key)
		}
	}
}

func TestPrivilegedRolePermissionsCannotBeSelfAssigned(t *testing.T) {
	mustBlock := []string{
		PermissionAdministrator,
		PermissionRolesManage,
		PermissionMembersBan,
		PermissionMembersTimeout,
		PermissionMembersRemove,
		PermissionChannelsManage,
		PermissionChannelsArchive,
		PermissionMessagesManage,
		PermissionPollsManage,
		PermissionThreadsManage,
		PermissionMentionEveryone,
		PermissionAuditLogView,
		PermissionAnalyticsView,
		PermissionEmojiManage,
		PermissionVoiceMute,
		PermissionVoiceMove,
		PermissionVoiceDeafen,
		PermissionAgentRulesManage,
		spaces.PermissionSpaceDelete,
		spaces.PermissionSpaceTransfer,
	}
	for _, perm := range mustBlock {
		if !isPrivilegedRolePermission(perm) {
			t.Errorf("%s must be treated as privileged for onboarding self-assignment", perm)
		}
	}
	if isPrivilegedRolePermission(PermissionMessagesRead) || isPrivilegedRolePermission(PermissionMessagesReact) {
		t.Error("ordinary non-privileged permissions were blocked from self-assignment")
	}
}

func TestCustomEmojiReactionNormalization(t *testing.T) {
	if got, err := normalizeMessageReactionEmoji("ce:emo_12345678"); err != nil || got != "ce:emo_12345678" {
		t.Errorf("valid custom emoji = %q, %v", got, err)
	}
	if _, err := normalizeMessageReactionEmoji("ce:bad emoji!"); err == nil {
		t.Error("expected invalid custom emoji ID to be rejected")
	}
	if got, err := normalizeMessageReactionEmoji("🔥"); err != nil || got != "🔥" {
		t.Errorf("standard emoji = %q, %v", got, err)
	}
}

func TestSpaceTemplatesValidation(t *testing.T) {
	for _, tpl := range []string{"", "engineering", "product", "design", "small_team"} {
		spec, ok := spaceTemplateByID(tpl)
		if !ok {
			t.Errorf("template %q should be valid", tpl)
		}
		if tpl != "" && (spec == nil || len(spec.TextChannels) == 0 || len(spec.Roles) == 0) {
			t.Errorf("template %q should define channels and roles", tpl)
		}
	}
	if _, ok := spaceTemplateByID("unknown-template"); ok {
		t.Error("unknown template should be rejected")
	}
}
