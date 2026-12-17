package db

import (
	"context"
	"database/sql"
)

var accountPurgeTables = []struct{ Table, Column string }{
	{"personal_library_grants", "recipient_id"},
	{"library_copy_operations", "actor_id"},
	{"personal_artifacts", "owner_id"},
	{"global_chat_members", "user_id"},
	{"friendships", "low_id"},
	{"friendships", "high_id"},
	{"global_reactions", "user_id"},
	{"personal_agent_identities", "owner_id"},
	{"sessions", "user_id"},
	{"device_sign_in_requests", "approved_user_id"},
	{"email_verification_tokens", "user_id"},
	{"password_reset_tokens", "user_id"},
	{"google_reauthentication_tokens", "user_id"},
	{"google_sign_in_flows", "user_id"},
	{"google_sign_in_flows", "reauthenticate_user_id"},
	{"realtime_tickets", "user_id"},
	{"account_setup_keys", "user_id"},
	{"email_outbox", "user_id"},
	{"account_controls", "user_id"},
	{"cloud_connections", "user_id"},
	{"space_provider_credentials", "user_id"},
	{"space_personal_item_state", "user_id"},
	{"space_conversation_reads", "user_id"},
	{"space_conversation_members", "user_id"},
	{"space_thread_reads", "user_id"},
	{"space_invitations", "invited_user_id"},
	{"space_invitations", "invited_by_user_id"},
	{"space_creation_requests", "user_id"},
	{"owner_storage_usage", "owner_user_id"},
	{"second_factor_challenges", "user_id"},
	{"account_backup_codes", "user_id"},
	{"account_second_factors", "user_id"},
	{"space_join_requests", "user_id"},
	{"space_join_requests", "invited_by_user_id"},
	{"project_members", "user_id"},
	{"space_agent_thread_reads", "user_id"},
	{"account_sign_in_keys", "user_id"},
	{"account_call_sessions", "user_id"},
}

var accountPurgeKept = map[string]string{
	"security_domains.owner_user_id":             "inactive domains accounting for retired or legally held blobs",
	"licenses.user_id":                           "the identity the anonymized users row requires",
	"account_deletion_requests.user_id":          "the record that the deletion ran",
	"space_messages.sender_user_id":              "messages in Spaces other people still use",
	"space_message_reactions.user_id":            "reactions on those messages",
	"space_message_attachments.uploader_user_id": "files attached to those messages",
	"space_conversations.created_by_user_id":     "chats in those Spaces",
	"space_conversations.left_user_id":           "who left a direct chat the other person keeps",
	"space_notes.creator_user_id":                "notes in those Spaces",
	"space_note_assets.uploader_user_id":         "files in those notes",
	"space_item_aliases.created_by_user_id":      "links in those Spaces",
	"space_library_uploads.user_id":              "uploads that became those files",
	"space_artifacts.created_by":                 "artifacts in those Spaces",
	"space_artifacts.updated_by":                 "artifacts in those Spaces",
	"space_artifact_versions.saved_by_user_id":   "the versions of those artifacts",
	"project_members.added_by_user_id":           "who added the Project's members",
	"space_storage_contributions.user_id":        "the storage those items count against",
	"space_upload_reservations.user_id":          "reservations in those Spaces",
	"library_files.uploader_user_id":             "those attachments' and notes' files",
	"library_exports.requested_by_user_id":       "exports of those Spaces",
	"library_legal_holds.created_by_user_id":     "holds on those Spaces",
	"space_events.actor_user_id":                 "activity in those Spaces, kept seven days",
	"space_library_audit_events.actor_user_id":   "the Library audit trail of those Spaces",
	"global_messages.sender_user_id":             "shared message history",
	"space_agents.owner_user_id":                 "the agent's name in those Spaces",
	"space_integrations.created_by":              "integrations made in those Spaces",
	"space_projects.created_by_user_id":          "projects in those Spaces",
	"space_tasks.created_by_user_id":             "tasks in those Spaces",
	"space_tasks.assignee_user_id":               "who those tasks were given to",
	"space_task_comments.author_user_id":         "comments on those tasks",
	"space_task_activity.actor_user_id":          "the history of those tasks",
	"space_task_relations.created_by_user_id":    "links between those tasks",
	"space_task_links.created_by_user_id":        "links on those tasks",
}

func AccountPurgeKept() map[string]string { return accountPurgeKept }

func purgeAccountDataTx(ctx context.Context, tx *sql.Tx, userID string) error {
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
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE space_id=$1 AND user_id=$2`, spaceID, userID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_agents SET updated_by_user_id=NULLIF(updated_by_user_id,$1),owner_user_id=NULLIF(owner_user_id,$1) WHERE updated_by_user_id=$1 OR owner_user_id=$1`, userID); err != nil {
		return err
	}
	for _, target := range accountPurgeTables {
		if target.Table == "personal_library_grants" {
			// Include expired recipient rows hidden from ordinary service reads.
			if err := retireLibraryGrantsTx(ctx, tx, userID, nil); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+target.Table+` WHERE `+target.Column+`=$1`, userID); err != nil {
			return err
		}
	}
	// Personal items and links have been removed. Retire only unheld objects;
	// the existing reconciliation job removes their bytes from object storage.
	ids, err := idsTx(ctx, tx, `SELECT b.id FROM library_blobs b JOIN security_domains d ON d.id=b.security_domain_id
 WHERE d.kind='personal' AND d.owner_user_id=$1 AND b.lifecycle_state='ready' ORDER BY b.id`, userID)
	if err != nil {
		return err
	}
	if _, err = retireLibraryBlobsIfUnusedTx(ctx, tx, ids); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE security_domains SET lifecycle_state='deleted',version=version+1,updated_at=now()
 WHERE owner_user_id=$1 AND kind='personal'`, userID)
	return err
}
