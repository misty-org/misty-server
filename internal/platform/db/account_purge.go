package db

import (
	"context"
	"database/sql"
)

var accountPurgeTables = []struct{ Table, Column string }{
	{"memory_file_versions", "owner_user_id"},
	{"memory_files", "owner_user_id"},
	{"memory_facts", "owner_user_id"},
	{"memory_events", "owner_user_id"},
	{"memory_uses", "owner_user_id"},
	{"memory_offers", "owner_user_id"},
	{"memory_refresh", "user_id"},
	{"memory_refresh_reads", "user_id"},
	{"owner_bot_group_messages", "owner_user_id"},
	{"owner_bot_groups", "owner_user_id"},
	{"owner_bot_exchanges", "owner_user_id"},
	{"history", "owner_user_id"},
	{"owner_calendar_events", "owner_user_id"},
	{"owner_calendar_settings", "owner_user_id"},
	{"owner_pages", "owner_user_id"},
	{"owner_bot_usage_daily", "owner_user_id"},
	{"owner_bot_questions", "owner_user_id"},
	{"owner_run_changes", "owner_user_id"},
	{"owner_run_passes", "owner_user_id"},
	{"owner_run_requests", "owner_user_id"},
	{"owner_runs", "owner_user_id"},
	{"owner_bot_jobs", "owner_user_id"},
	{"owner_bot_conversations", "owner_user_id"},
	{"owner_bot_card_versions", "owner_user_id"},
	{"owner_bot_mentions", "owner_user_id"},
	{"owner_bots", "owner_user_id"},
	{"account_recovery_requests", "user_id"},
	{"account_device_revocations", "user_id"},
	{"account_device_confirmations", "user_id"},
	{"account_devices", "user_id"},
	{"device_presence", "user_id"},
	{"owner_drafts", "user_id"},
	{"owner_agent_messages", "owner_user_id"},
	{"owner_build_threads", "owner_user_id"},
	{"user_work_sync", "user_id"},
	{"user_blocks", "blocker_id"},
	{"user_blocks", "blocked_id"},
	{"invite_codes", "user_id"},
	{"web_handoff_codes", "user_id"},
	{"task_push_news", "user_id"},
	{"user_notification_prefs", "user_id"},
	{"user_space_sidebar_prefs", "user_id"},
	{"space_scheduled_messages", "user_id"},
	{"space_message_reminders", "user_id"},
	{"user_saved_messages", "user_id"},
	{"user_person_notes", "owner_user_id"},
	{"user_person_notes", "target_user_id"},
	{"user_emoji_favorites", "user_id"},
	{"space_poll_votes", "user_id"},
	{"space_calendar_event_rsvps", "user_id"},
	{"space_bans", "user_id"},
	{"space_thread_members", "user_id"},
	{"notification_settings", "user_id"},
	{"session_push_targets", "user_id"},
	{"sessions", "user_id"},
	{"device_pairing_offers", "user_id"},
	{"device_sign_in_requests", "approved_user_id"},
	{"password_reset_tokens", "user_id"},
	{"oauth_sign_in_flows", "reauthenticate_user_id"},
	{"oauth_sign_in_flows", "user_id"},
	{"realtime_tickets", "user_id"},
	{"account_setup_keys", "user_id"},
	{"email_outbox", "user_id"},
	{"account_controls", "user_id"},
	{"permit_rules", "owner_user_id"},
	{"permit_rules", "user_id"},
	{"read_positions", "user_id"},
	{"space_conversation_members", "user_id"},
	{"space_invitations", "invited_user_id"},
	{"space_invitations", "invited_by_user_id"},
	{"owner_queued_attachments", "owner_user_id"},
	{"owner_queued_messages", "owner_user_id"},
	{"owner_agent_turns", "owner_user_id"},
	{"shared_build_chat_actions", "user_id"},
	{"shared_build_chat_viewers", "user_id"},
	{"shared_build_chats", "owner_user_id"},
	{"owner_agent_sessions", "owner_user_id"},
	{"owner_workspace_threads", "owner_user_id"},
	{"owner_workspaces", "owner_user_id"},
	{"second_factor_challenges", "user_id"},
	{"account_backup_codes", "user_id"},
	{"account_second_factors", "user_id"},
	{"space_join_requests", "user_id"},
	{"space_join_requests", "invited_by_user_id"},
	{"space_team_members", "user_id"},
	{"space_shared_members", "user_id"},
	{"space_shared_workspace_members", "user_id"},
	{"space_shared_workspace_invites", "invited_user_id"},
	{"space_shared_workspace_invites", "invited_by_user_id"},
	{"space_shared_workspace_transfers", "from_user_id"},
	{"space_shared_workspace_transfers", "to_user_id"},
	{"space_comment_mentions", "mentioned_user_id"},
	{"space_project_people", "user_id"},
	{"space_task_views", "owner_user_id"},
	{"space_task_favorites", "user_id"},
	{"space_task_subscriptions", "user_id"},
	{"space_task_inbox", "user_id"},
	{"account_sign_in_keys", "user_id"},
	{"account_call_sessions", "user_id"},
	{"account_totals", "user_id"},
}

var accountPurgeKept = map[string]string{
	"account_deletion_requests.user_id":                      "the record that the deletion ran",
	"space_messages.sender_user_id":                          "messages in Spaces other people still use",
	"space_polls.created_by_user_id":                         "polls in Spaces other people still use",
	"space_calendar_events.created_by_user_id":               "events in Spaces other people still use",
	"reactions.user_id":                                      "reactions in those Spaces",
	"space_message_attachments.uploader_user_id":             "files attached to those messages",
	"space_conversations.created_by_user_id":                 "chats in those Spaces",
	"space_conversations.left_user_id":                       "who left a direct chat the other person keeps",
	"space_library_uploads.user_id":                          "uploads that became those files",
	"space_artifacts.created_by":                             "artifacts in those Spaces",
	"space_artifacts.updated_by":                             "artifacts in those Spaces",
	"space_artifacts.trashed_by":                             "who put those artifacts in Trash",
	"space_artifact_versions.saved_by_user_id":               "the versions of those artifacts",
	"space_team_members.added_by_user_id":                    "who added the Team's members",
	"space_events.actor_user_id":                             "activity in those Spaces, kept seven days",
	"space_teams.created_by_user_id":                         "teams in those Spaces",
	"space_tasks.created_by_user_id":                         "tasks in those Spaces",
	"space_tasks.assignee_user_id":                           "who those tasks were given to",
	"history.actor_user_id":                                  "who changed tasks and rules in those Spaces",
	"space_task_relations.created_by_user_id":                "links between those tasks",
	"space_task_links.created_by_user_id":                    "links on those tasks",
	"space_task_resources.created_by_user_id":                "links pinned in those Spaces",
	"space_task_inbox.actor_user_id":                         "who other people's news is about",
	"space_projects.created_by_user_id":                      "projects in those Spaces",
	"space_projects.lead_user_id":                            "who led those projects",
	"space_project_updates.author_user_id":                   "updates on those projects",
	"memory_exclusions.set_by_user_id":                       "who turned memory off for those places",
	"space_shared_workspaces.created_by":                     "workspaces in those Spaces",
	"space_shared_chats.created_by":                          "chats in those workspaces",
	"space_shared_turns.user_id":                             "messages in those chats",
	"space_shared_turns.canceled_by":                         "who stopped those messages",
	"space_shared_turn_question_answers.answered_by_user_id": "answers in shared workspaces other people still use",
	"permit_rules.updated_by":                                "who last changed what agents may do in those Spaces",
	"space_team_skills.updated_by":                           "who managed Space team skills",
	"space_team_mcp_servers.updated_by":                      "who managed Space team MCP server entries",
	"space_team_model_guides.updated_by":                     "who updated the Space model selection guide",
	"space_shared_workspace_members.added_by":                "who granted access to a shared workspace",
	"space_shared_workspace_teams.added_by":                  "who shared a workspace with a Space team",
	"comments.author_user_id":                                "comments in those Spaces",
	"comments.resolved_by_user_id":                           "who resolved those comments",
	"space_comment_mentions.actor_user_id":                   "who mentioned collaborators in artifact comments",
	"space_bans.banned_by_user_id":                           "who banned a member in a Space",
	"space_automod_rules.created_by_user_id":                 "who created an auto-moderation rule in a Space",
	"space_invite_links.created_by_user_id":                  "who created a Space invite link",
	"space_custom_emoji.created_by_user_id":                  "who uploaded a custom emoji in a Space",
	"space_stickers.created_by_user_id":                      "who uploaded a sticker in a Space",
	"space_threads.created_by_user_id":                       "who created a thread in a Space",
	"space_threads.closed_by_user_id":                        "who closed a thread in a Space",
	"space_thread_members.added_by_user_id":                  "who added someone to a thread in a Space",
	"space_channel_links.created_by_user_id":                 "who pinned a link in a Space channel",
	"space_conversations.archived_by_user_id":                "who archived a channel in a Space",
}

func AccountPurgeKept() map[string]string { return accountPurgeKept }

func purgeAccountDataTx(ctx context.Context, tx *sql.Tx, userID string) error {
	// Erase Memory files and versions first so membership removal never triggers 30-day departure retention.
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_file_versions WHERE owner_user_id=$1`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_files WHERE owner_user_id=$1`, userID); err != nil {
		return err
	}
	// Their private pages go with them. Trash is emptied of what is this old the next time it is looked at.
	if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at='epoch',trashed_by=NULL
		WHERE id IN (
			SELECT a.id FROM space_artifacts a`+artifactAround+`
			WHERE a.created_by=$1 AND a.page_id IS NULL AND NOT `+artifactOpen+`
		)`, userID); err != nil {
		return err
	}
	if err := handOverSharedSpacesTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE spaces SET lifecycle_state='pending_deletion',
		deletion_requested_at=COALESCE(deletion_requested_at,NOW()),permanent_delete_after=NOW(),updated_at=NOW()
		WHERE owner_user_id=$1`, userID); err != nil {
		return err
	}
	shared, err := idsTx(ctx, tx, `SELECT m.space_id FROM space_members m JOIN spaces s ON s.id=m.space_id
		WHERE m.user_id=$1 AND s.owner_user_id<>$1 ORDER BY m.space_id`, userID)
	if err != nil {
		return err
	}
	for _, spaceID := range shared {
		if err := dropMemberPrivateChannelsTx(ctx, tx, spaceID, userID, userID); err != nil {
			return err
		}
		if err := notifySharedBuildChatsOnMemberDepartureTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE space_id=$1 AND user_id=$2`, spaceID, userID); err != nil {
			return err
		}
	}
	if err := purgeAccountReportsTx(ctx, tx, userID); err != nil {
		return err
	}
	for _, target := range accountPurgeTables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+target.Table+` WHERE `+target.Column+`=$1`, userID); err != nil {
			return err
		}
	}
	return nil
}
