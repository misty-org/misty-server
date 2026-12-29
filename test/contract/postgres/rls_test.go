package db

import (
	"testing"
)

func TestArchivedRecordsAreNotAccessibleToApplicationRole(t *testing.T) {
	database := openTestDatabase(t)
	var hidden, archived bool
	if err := database.Conn.QueryRow(`SELECT CASE WHEN to_regnamespace('misty_archive') IS NULL THEN true ELSE NOT has_schema_privilege('misty_app','misty_archive','USAGE') END,to_regclass('public.hosted_ai_wallets') IS NULL AND to_regclass('public.payment_purchase_reversals') IS NULL`).Scan(&hidden, &archived); err != nil || !hidden || !archived {
		t.Fatalf("archive exposed: hidden=%v archived=%v err=%v", hidden, archived, err)
	}
}

func TestTablesHaveRowLevelSecurityEnabled(t *testing.T) {
	database := openTestDatabase(t)

	tables := []string{
		"users",
		"sessions",
		"password_reset_tokens",
		"owner_storage_usage",
		"spaces",
		"space_members",
		"space_invitations",
		"space_messages",
		"space_message_reactions",
		"space_conversations",
		"space_conversation_members",
		"space_events",
		"abuse_blocks",
		"realtime_tickets",
		"space_creation_requests",
		"account_controls",
		"account_setup_keys",
		"account_devices",
		"device_presence",
		"space_artifacts",
		"space_artifact_versions",
		"space_team_members",
		"space_teams",
		"space_tasks",
		"space_task_labels",
		"space_task_label_links",
		"space_task_comments",
		"space_task_activity",
		"space_projects",
		"space_project_teams",
		"space_project_people",
		"space_project_milestones",
		"space_project_updates",
		"space_task_resources",
		"space_team_cycles",
		"space_task_comment_reactions",
		"space_task_views",
		"space_task_favorites",
		"space_task_subscriptions",
		"space_task_inbox",
		"space_reports",
		"space_report_files",
		"memory_facts",
		"memory_fact_subjects",
		"memory_fact_sources",
		"memory_events",
		"memory_uses",
		"memory_exclusions",
		"memory_refresh",
		"memory_refresh_reads",
		"memory_offers",
		"space_permission_documents",
		"owner_permission_documents",
		"owner_runs",
		"owner_run_passes",
		"owner_run_documents",
		"owner_run_sources",
		"owner_run_changes",
		"owner_bot_conversations",
		"space_shared_workspaces",
		"space_shared_members",
		"space_shared_chats",
		"space_shared_turns",
		"server_owner",
		"server_owner_codes",
	}

	for _, table := range tables {
		var rowSecurityEnabled bool
		var rowSecurityForced bool
		err := database.Conn.QueryRow(
			`SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE oid = $1::regclass`,
			table,
		).Scan(&rowSecurityEnabled, &rowSecurityForced)
		if err != nil {
			t.Fatalf("failed to inspect RLS settings for %s: %v", table, err)
		}
		if !rowSecurityEnabled {
			t.Fatalf("%s has row-level security disabled", table)
		}
		if !rowSecurityForced {
			t.Fatalf("%s does not force row-level security for table owners", table)
		}

		var policyCount int
		err = database.Conn.QueryRow(
			`SELECT COUNT(*) FROM pg_policies WHERE schemaname = 'public' AND tablename = $1`,
			table,
		).Scan(&policyCount)
		if err != nil {
			t.Fatalf("failed to inspect RLS policies for %s: %v", table, err)
		}
		if policyCount == 0 {
			t.Fatalf("%s has RLS enabled without policies", table)
		}
	}
}
