package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// The largest body a run may send. Each handler still has its own, smaller limit.
const maxRunRequestBytes = 4 << 20

// runRoute is what a request made with a run's pass needs.
type runRoute struct {
	// tool is the app's tool behind the request. Its page and rule are what the request needs. Empty is what every run
	// may do for itself: read the documents, ask what is allowed, and ask its owner.
	tool string
	// rule replaces the tool's own.
	rule string
	// audience is who sees what comes of it, when that isn't what the tool says.
	audience string
	// not are parts of the body no agent may send.
	not string
	// trashes is the tool instead, when the body puts the file in the trash or takes it out.
	trashes string
	// pageRule replaces it when the request says which file it is about.
	pageRule string
	// staging only puts bytes where a later request can use them. That request is the change, so it alone uses up a yes
	// and counts for the hour.
	staging bool
	// job holds for a Bot's own job and its own requests, which need no document.
	job bool
	// name is the method and pattern it was found by.
	name string
}

// runRoutes is the one list of what a run's pass opens, by method and pattern. A request that isn't in it is refused,
// whatever else would allow it.
var runRoutes = func() map[string]runRoute {
	routes := map[string]runRoute{}
	add := func(route runRoute, patterns ...string) {
		for _, pattern := range patterns {
			route.name = pattern
			routes[pattern] = route
		}
	}
	add(runRoute{}, "POST /me/runs/check", "GET /me/runs/document", "GET /me/runs/permit",
		"POST /me/bots/questions", "GET /me/bots/questions", "GET /me/bots/questions/{questionID}",
		"POST /me/bots/questions/{questionID}/withdraw",
		"POST /me/agent-messages", "GET /me/agent-messages", "POST /me/agent-messages/{id}/reply")

	add(runRoute{tool: "spaces.list"}, "GET /spaces")
	add(runRoute{tool: "spaces.info"}, "GET /spaces/{spaceID}")
	add(runRoute{tool: "spaces.members_list"}, "GET /spaces/{spaceID}/members")
	add(runRoute{tool: "spaces.roles_list"}, "GET /spaces/{spaceID}/roles")
	add(runRoute{tool: "spaces.channels_list"}, "GET /spaces/{spaceID}/conversations")
	add(runRoute{tool: "spaces.messages_read"}, "GET /spaces/{spaceID}/messages", "GET /spaces/{spaceID}/conversations/{conversationID}/messages")
	add(runRoute{tool: "spaces.messages_search"}, "GET /spaces/{spaceID}/messages/search")
	add(runRoute{tool: "spaces.thread_read"}, "GET /spaces/{spaceID}/messages/{messageID}/replies")
	// An agent makes, changes and deletes channels. Who is let into one, and direct messages, are for people.
	add(runRoute{tool: "spaces.channel_create", not: "participants participant_user_ids user_id overwrites"}, "POST /spaces/{spaceID}/conversations")
	add(runRoute{tool: "spaces.channel_update", not: "overwrites"}, "PATCH /spaces/{spaceID}/conversations/{conversationID}")
	add(runRoute{tool: "spaces.category_create", not: "overwrites"}, "POST /spaces/{spaceID}/categories")
	add(runRoute{tool: "spaces.category_update", not: "overwrites"}, "PATCH /spaces/{spaceID}/categories/{categoryID}")
	add(runRoute{tool: "spaces.rename", not: "general_channel_name general_channel_topic trash_retention_days"}, "PATCH /spaces/{spaceID}")
	add(runRoute{tool: "spaces.delete"}, "DELETE /spaces/{spaceID}")
	add(runRoute{tool: "spaces.channel_archive"}, "POST /spaces/{spaceID}/conversations/{conversationID}/archive")
	add(runRoute{tool: "spaces.channel_delete"}, "DELETE /spaces/{spaceID}/conversations/{conversationID}")
	add(runRoute{tool: "spaces.category_delete"}, "DELETE /spaces/{spaceID}/categories/{categoryID}")
	add(runRoute{tool: "spaces.message_delete"},
		"DELETE /spaces/{spaceID}/messages/{messageID}", "DELETE /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}")
	add(runRoute{tool: "spaces.member_remove"}, "DELETE /spaces/{spaceID}/members/{userID}")
	// A ban can take someone's messages with it, for good.
	add(runRoute{tool: "spaces.member_ban", not: "delete_message_hours"}, "POST /spaces/{spaceID}/bans", "DELETE /spaces/{spaceID}/bans/{userID}")
	add(runRoute{tool: "spaces.member_timeout"}, "PUT /spaces/{spaceID}/members/{userID}/timeout")
	add(runRoute{tool: "spaces.member_roles"}, "PUT /spaces/{spaceID}/members/{userID}/roles")
	add(runRoute{tool: "spaces.role_save"}, "POST /spaces/{spaceID}/roles", "PATCH /spaces/{spaceID}/roles/{roleID}")
	add(runRoute{tool: "spaces.role_delete"}, "DELETE /spaces/{spaceID}/roles/{roleID}")
	add(runRoute{tool: "spaces.invite_revoke"}, "DELETE /spaces/{spaceID}/invitations/{inviteID}")
	add(runRoute{tool: "spaces.pin"},
		"PUT /spaces/{spaceID}/messages/{messageID}/pin", "DELETE /spaces/{spaceID}/messages/{messageID}/pin",
		"PUT /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/pin",
		"DELETE /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/pin")
	add(runRoute{tool: "spaces.mark_read", audience: agentrules.Owner},
		"POST /spaces/{spaceID}/read", "POST /spaces/{spaceID}/conversations/{conversationID}/read")
	add(runRoute{tool: "spaces.message_send"}, "POST /spaces/{spaceID}/messages", "POST /spaces/{spaceID}/conversations/{conversationID}/messages")
	add(runRoute{tool: "spaces.message_edit"},
		"PUT /spaces/{spaceID}/messages/{messageID}", "PUT /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}")
	add(runRoute{tool: "spaces.react"},
		"PUT /spaces/{spaceID}/messages/{messageID}/reactions/{emoji}", "DELETE /spaces/{spaceID}/messages/{messageID}/reactions/{emoji}",
		"PUT /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/reactions/{emoji}",
		"DELETE /spaces/{spaceID}/conversations/{conversationID}/messages/{messageID}/reactions/{emoji}")
	add(runRoute{tool: "spaces.invite_create"}, "POST /spaces/{spaceID}/invitations")
	add(runRoute{tool: "spaces.create"}, "POST /spaces")
	add(runRoute{tool: "spaces.leave"}, "POST /spaces/{spaceID}/leave")
	add(runRoute{tool: "spaces.bans_list"}, "GET /spaces/{spaceID}/bans")
	add(runRoute{tool: "spaces.invites_list"}, "GET /spaces/{spaceID}/invitations")
	add(runRoute{tool: "spaces.invite_resend"}, "POST /spaces/{spaceID}/invitations/{inviteID}/resend")
	add(runRoute{tool: "spaces.invite_links_list"}, "GET /spaces/{spaceID}/invite-links")
	// A link an agent makes opens the Space and nothing more: which role and private channels come with one is for people.
	add(runRoute{tool: "spaces.invite_link_create", not: "role_id channel_ids"}, "POST /spaces/{spaceID}/invite-links")
	add(runRoute{tool: "spaces.invite_link_delete"}, "DELETE /spaces/{spaceID}/invite-links/{linkID}")
	add(runRoute{tool: "spaces.join_requests_list"}, "GET /spaces/{spaceID}/join-requests")
	add(runRoute{tool: "spaces.join_request_answer"}, "POST /spaces/{spaceID}/join-requests/{userID}")
	add(runRoute{tool: "spaces.pins_list"}, "GET /spaces/{spaceID}/pins", "GET /spaces/{spaceID}/conversations/{conversationID}/pins")
	add(runRoute{tool: "spaces.threads_list"}, "GET /spaces/{spaceID}/threads")
	// Who is let into a private thread is for people.
	add(runRoute{tool: "spaces.thread_create", not: "is_private member_user_ids attachment_ids"}, "POST /spaces/{spaceID}/threads")
	add(runRoute{tool: "spaces.thread_update"}, "PATCH /spaces/{spaceID}/messages/{messageID}/thread")
	add(runRoute{tool: "spaces.thread_follow", audience: agentrules.Owner},
		"PUT /spaces/{spaceID}/messages/{messageID}/thread/mute",
		"DELETE /spaces/{spaceID}/messages/{messageID}/thread/mute",
		"DELETE /spaces/{spaceID}/messages/{messageID}/thread/follow",
		"PUT /spaces/{spaceID}/messages/{messageID}/thread/follow")
	add(runRoute{tool: "spaces.posts_list"}, "GET /spaces/{spaceID}/conversations/{conversationID}/posts")
	add(runRoute{tool: "spaces.message_forward"}, "POST /spaces/{spaceID}/messages/{messageID}/forward")
	add(runRoute{tool: "spaces.message_unread", audience: agentrules.Owner}, "POST /spaces/{spaceID}/messages/{messageID}/unread")
	add(runRoute{tool: "spaces.messages_around"}, "GET /spaces/{spaceID}/messages/{messageID}/around")
	add(runRoute{tool: "spaces.read_all", audience: agentrules.Owner}, "POST /spaces/{spaceID}/read-all")
	add(runRoute{tool: "spaces.poll_create"}, "POST /spaces/{spaceID}/polls")
	add(runRoute{tool: "spaces.poll_vote"}, "PUT /spaces/{spaceID}/polls/{pollID}/vote")
	add(runRoute{tool: "spaces.poll_close"}, "POST /spaces/{spaceID}/polls/{pollID}/close")
	add(runRoute{tool: "spaces.poll_delete"}, "DELETE /spaces/{spaceID}/polls/{pollID}")
	add(runRoute{tool: "spaces.events_list"}, "GET /spaces/{spaceID}/events")
	add(runRoute{tool: "spaces.event_create"}, "POST /spaces/{spaceID}/events")
	add(runRoute{tool: "spaces.event_rsvp"}, "PUT /spaces/{spaceID}/events/{eventID}/rsvp")
	add(runRoute{tool: "spaces.event_delete"}, "DELETE /spaces/{spaceID}/events/{eventID}")
	add(runRoute{tool: "spaces.emoji_list"}, "GET /spaces/{spaceID}/emoji")
	add(runRoute{tool: "spaces.emoji_delete"}, "DELETE /spaces/{spaceID}/emoji/{emojiID}")
	add(runRoute{tool: "spaces.stickers_list"}, "GET /spaces/{spaceID}/stickers")
	add(runRoute{tool: "spaces.audit_log"}, "GET /spaces/{spaceID}/audit-log")
	add(runRoute{tool: "spaces.analytics"}, "GET /spaces/{spaceID}/analytics")
	add(runRoute{tool: "spaces.automod_list"}, "GET /spaces/{spaceID}/automod-rules")
	add(runRoute{tool: "spaces.automod_save"}, "PATCH /spaces/{spaceID}/automod-rules/{ruleID}", "POST /spaces/{spaceID}/automod-rules")
	add(runRoute{tool: "spaces.automod_delete"}, "DELETE /spaces/{spaceID}/automod-rules/{ruleID}")
	add(runRoute{tool: "spaces.welcome_get"}, "GET /spaces/{spaceID}/welcome")
	add(runRoute{tool: "spaces.welcome_set"}, "PUT /spaces/{spaceID}/welcome")
	add(runRoute{tool: "spaces.onboarding_get"}, "GET /spaces/{spaceID}/onboarding")
	add(runRoute{tool: "spaces.onboarding_set"}, "PUT /spaces/{spaceID}/onboarding")
	add(runRoute{tool: "spaces.role_duplicate"}, "POST /spaces/{spaceID}/roles/{roleID}/duplicate")
	add(runRoute{tool: "spaces.role_order"}, "PUT /spaces/{spaceID}/roles/order")
	add(runRoute{tool: "spaces.channel_duplicate"}, "POST /spaces/{spaceID}/conversations/{conversationID}/duplicate")
	add(runRoute{tool: "spaces.channel_place"}, "PUT /spaces/{spaceID}/conversations/{conversationID}/place")
	add(runRoute{tool: "spaces.channel_join"}, "POST /spaces/{spaceID}/conversations/{conversationID}/join")
	add(runRoute{tool: "spaces.channel_links_list"}, "GET /spaces/{spaceID}/channel-links")
	add(runRoute{tool: "spaces.channel_link_add"}, "POST /spaces/{spaceID}/channel-links")
	add(runRoute{tool: "spaces.channel_link_delete"}, "DELETE /spaces/{spaceID}/channel-links/{linkID}")
	add(runRoute{tool: "spaces.shared_media"}, "GET /spaces/{spaceID}/shared-media")
	add(runRoute{tool: "spaces.voice_status"}, "PUT /spaces/{spaceID}/conversations/{conversationID}/voice-status")

	// The owner's own things. A scheduled message counts as its Space's and channel's, which serveRun looks up.
	add(runRoute{tool: "me.status_get"}, "GET /me/status")
	add(runRoute{tool: "me.status_set"}, "PUT /me/status")
	add(runRoute{tool: "me.saved_list"}, "GET /me/saved-messages")
	add(runRoute{tool: "me.saved_add", audience: agentrules.Owner}, "PUT /me/saved-messages")
	add(runRoute{tool: "me.saved_remove"}, "DELETE /me/saved-messages/{messageID}")
	add(runRoute{tool: "me.scheduled_list"}, "GET /me/scheduled-messages")
	add(runRoute{tool: "me.scheduled_create", not: "artifact_ids attachment_ids"}, "POST /me/scheduled-messages")
	add(runRoute{tool: "me.scheduled_update"}, "PATCH /me/scheduled-messages/{scheduledID}")
	add(runRoute{tool: "me.scheduled_delete", audience: agentrules.Owner}, "DELETE /me/scheduled-messages/{scheduledID}")
	add(runRoute{tool: "me.scheduled_send_now"}, "POST /me/scheduled-messages/{scheduledID}/send-now")
	add(runRoute{tool: "me.reminders_list"}, "GET /me/reminders")
	add(runRoute{tool: "me.reminder_add", audience: agentrules.Owner}, "POST /me/reminders")
	add(runRoute{tool: "me.reminder_delete"}, "DELETE /me/reminders/{reminderID}")
	add(runRoute{tool: "me.unread_list"}, "GET /me/unread-channels")
	add(runRoute{tool: "me.waiting_list"}, "GET /me/waiting")
	add(runRoute{tool: "me.notifications_get"}, "GET /me/notification-prefs")
	add(runRoute{tool: "me.notifications_set"}, "PUT /me/notification-prefs")
	add(runRoute{tool: "me.search"}, "GET /search")

	add(runRoute{tool: "teams.list"}, "GET /spaces/{spaceID}/teams")
	add(runRoute{tool: "teams.get"}, "GET /spaces/{spaceID}/teams/{teamID}/members")
	add(runRoute{tool: "teams.setup_get"}, "GET /spaces/{spaceID}/team-setups", "GET /spaces/{spaceID}/task-labels", "GET /spaces/{spaceID}/team-cycles")
	add(runRoute{tool: "teams.task_list"}, "GET /spaces/{spaceID}/tasks")
	add(runRoute{tool: "teams.task_get"}, "GET /spaces/{spaceID}/tasks/{taskID}")
	add(runRoute{tool: "teams.task_search"}, "GET /spaces/{spaceID}/tasks/search")
	add(runRoute{tool: "teams.project_list"}, "GET /spaces/{spaceID}/projects")
	add(runRoute{tool: "teams.project_get"}, "GET /spaces/{spaceID}/projects/{projectID}", "GET /spaces/{spaceID}/project-updates")
	add(runRoute{tool: "teams.task_create"}, "POST /spaces/{spaceID}/tasks")
	add(runRoute{tool: "teams.task_duplicate"}, "POST /spaces/{spaceID}/tasks/{taskID}/duplicate")
	add(runRoute{tool: "teams.project_create"}, "POST /spaces/{spaceID}/projects")
	add(runRoute{tool: "teams.task_update"}, "PATCH /spaces/{spaceID}/tasks/{taskID}")
	add(runRoute{tool: "teams.task_move"}, "POST /spaces/{spaceID}/tasks/{taskID}/move")
	add(runRoute{tool: "teams.task_link_add"}, "POST /spaces/{spaceID}/tasks/{taskID}/links", "DELETE /spaces/{spaceID}/tasks/{taskID}/links/{linkID}")
	add(runRoute{tool: "teams.task_relation_add"},
		"POST /spaces/{spaceID}/tasks/{taskID}/relations", "DELETE /spaces/{spaceID}/tasks/{taskID}/relations/{relationID}")
	add(runRoute{tool: "teams.project_update"}, "PATCH /spaces/{spaceID}/projects/{projectID}")
	add(runRoute{tool: "teams.task_delete"}, "DELETE /spaces/{spaceID}/tasks/{taskID}")
	add(runRoute{tool: "teams.project_delete"}, "DELETE /spaces/{spaceID}/projects/{projectID}")
	add(runRoute{tool: "teams.delete"}, "DELETE /spaces/{spaceID}/teams/{teamID}")
	add(runRoute{tool: "teams.create"}, "POST /spaces/{spaceID}/teams")
	add(runRoute{tool: "teams.update", not: "private"}, "PATCH /spaces/{spaceID}/teams/{teamID}")
	add(runRoute{tool: "teams.setup_update"}, "PATCH /spaces/{spaceID}/teams/{teamID}/setup", "PUT /spaces/{spaceID}/team-order")
	add(runRoute{tool: "teams.label_manage"}, "POST /spaces/{spaceID}/task-labels", "PATCH /spaces/{spaceID}/task-labels/{labelID}")
	add(runRoute{tool: "teams.label_delete"}, "DELETE /spaces/{spaceID}/task-labels/{labelID}")
	add(runRoute{tool: "teams.comment_delete"}, "DELETE /spaces/{spaceID}/task-comments/{commentID}")
	add(runRoute{tool: "teams.task_comment_add"}, "POST /spaces/{spaceID}/tasks/{taskID}/comments")
	add(runRoute{tool: "teams.comment_edit", not: "resolved"}, "PATCH /spaces/{spaceID}/task-comments/{commentID}")
	add(runRoute{tool: "teams.task_attach"}, "POST /spaces/{spaceID}/tasks/{taskID}/attachments")
	add(runRoute{tool: "teams.task_attach", staging: true},
		"POST /spaces/{spaceID}/library/uploads/{uploadID}/finalize",
		"POST /spaces/{spaceID}/library/uploads/{uploadID}/abort")
	add(runRoute{tool: "teams.task_attach", not: "conversation_id", staging: true}, "POST /spaces/{spaceID}/library/uploads")
	add(runRoute{tool: "teams.project_update_add"}, "POST /spaces/{spaceID}/projects/{projectID}/updates")
	add(runRoute{tool: "teams.member_add"}, "POST /spaces/{spaceID}/teams/{teamID}/members")
	add(runRoute{tool: "teams.member_set"}, "PATCH /spaces/{spaceID}/teams/{teamID}/members/{userID}")
	add(runRoute{tool: "teams.member_remove"}, "DELETE /spaces/{spaceID}/teams/{teamID}/members/{userID}")
	add(runRoute{tool: "teams.cycle_update"}, "PATCH /spaces/{spaceID}/team-cycles/{cycleID}")
	add(runRoute{tool: "teams.cycle_days"}, "GET /spaces/{spaceID}/team-cycles/{cycleID}/days")
	add(runRoute{tool: "teams.project_update_edit"}, "PATCH /spaces/{spaceID}/project-updates/{updateID}")
	add(runRoute{tool: "teams.project_update_delete"}, "DELETE /spaces/{spaceID}/project-updates/{updateID}")
	add(runRoute{tool: "teams.comment_react"}, "PUT /spaces/{spaceID}/task-comments/{commentID}/reactions")
	add(runRoute{tool: "teams.favorites_list"}, "GET /spaces/{spaceID}/task-favorites")
	add(runRoute{tool: "teams.favorites_set", audience: agentrules.Owner}, "PUT /spaces/{spaceID}/task-favorites")
	add(runRoute{tool: "teams.inbox_list"}, "GET /spaces/{spaceID}/task-inbox")
	add(runRoute{tool: "teams.inbox_read", audience: agentrules.Owner},
		"PATCH /spaces/{spaceID}/task-inbox/{itemID}",
		"POST /spaces/{spaceID}/task-inbox/read")
	add(runRoute{tool: "teams.inbox_archive", audience: agentrules.Owner},
		"DELETE /spaces/{spaceID}/task-inbox",
		"DELETE /spaces/{spaceID}/task-inbox/{itemID}")
	add(runRoute{tool: "teams.inbox_restore", audience: agentrules.Owner}, "POST /spaces/{spaceID}/task-inbox/restore")
	add(runRoute{tool: "teams.label_merge"}, "POST /spaces/{spaceID}/task-labels/{labelID}/merge")
	add(runRoute{tool: "teams.resources_list"}, "GET /spaces/{spaceID}/task-resources")
	add(runRoute{tool: "teams.resource_add"}, "POST /spaces/{spaceID}/task-resources")
	add(runRoute{tool: "teams.resource_delete"}, "DELETE /spaces/{spaceID}/task-resources/{resourceID}")
	add(runRoute{tool: "teams.views_list"}, "GET /spaces/{spaceID}/task-views")
	add(runRoute{tool: "teams.view_save"}, "PATCH /spaces/{spaceID}/task-views/{viewID}", "POST /spaces/{spaceID}/task-views")
	add(runRoute{tool: "teams.view_delete"}, "DELETE /spaces/{spaceID}/task-views/{viewID}")
	add(runRoute{tool: "teams.task_subscribe"}, "PUT /spaces/{spaceID}/tasks/{taskID}/subscription")
	add(runRoute{tool: "teams.task_remind", audience: agentrules.Owner}, "PUT /spaces/{spaceID}/tasks/{taskID}/reminder")
	add(runRoute{tool: "teams.task_history"}, "GET /spaces/{spaceID}/tasks/{taskID}/descriptions")

	add(runRoute{tool: "library.list"}, "GET /spaces/{spaceID}/artifacts")
	add(runRoute{tool: "library.get"}, "GET /spaces/{spaceID}/artifacts/{artifactID}")
	add(runRoute{tool: "library.read"}, "GET /spaces/{spaceID}/artifacts/{artifactID}/content")
	add(runRoute{tool: "library.comments_list"}, "GET /spaces/{spaceID}/artifacts/{artifactID}/comments", "GET /spaces/{spaceID}/comments")
	add(runRoute{tool: "library.versions_list"}, "GET /spaces/{spaceID}/artifacts/{artifactID}/versions")
	add(runRoute{tool: "library.save", pageRule: "edit", staging: true},
		"POST /spaces/{spaceID}/artifacts/uploads", "POST /spaces/{spaceID}/artifacts/uploads/{uploadID}/complete")
	add(runRoute{tool: "library.save"}, "POST /spaces/{spaceID}/artifacts")
	add(runRoute{tool: "library.save", rule: "edit"}, "POST /spaces/{spaceID}/artifacts/{artifactID}/versions")
	add(runRoute{tool: "library.comments_reply"}, "POST /spaces/{spaceID}/comments/{threadID}/replies")
	add(runRoute{tool: "library.comments_resolve"},
		"POST /spaces/{spaceID}/comments/{threadID}/resolve",
		"POST /spaces/{spaceID}/comments/{threadID}/reopen")
	add(runRoute{tool: "library.comments_delete"}, "DELETE /spaces/{spaceID}/comments/{threadID}")
	add(runRoute{tool: "library.comments_add"}, "POST /spaces/{spaceID}/artifacts/{artifactID}/comments")
	add(runRoute{tool: "library.version_restore"}, "POST /spaces/{spaceID}/artifacts/{artifactID}/versions/{version}/restore")
	// Sharing a private page is for people.
	add(runRoute{tool: "library.rename", trashes: "library.delete", not: "shared"}, "PATCH /spaces/{spaceID}/artifacts/{artifactID}")
	add(runRoute{tool: "pages.add_to_library"}, "POST /me/pages/{pageID}/add-to-library")

	add(runRoute{tool: "memory.recall"}, "POST /me/memory-recall", "POST /me/memory-brief", "GET /me/memory-files", "GET /me/memory-files/search")
	add(runRoute{tool: "memory.open"}, "GET /me/memory-facts/{factID}", "GET /me/memory-events/{eventID}", "GET /me/memory-files/{fileID}",
		"GET /me/memory-files/{fileID}/versions")
	add(runRoute{tool: "memory.remember"}, "POST /me/memory-facts", "POST /me/memory-offers", "PUT /me/memory-files", "PUT /me/memory-files/{fileID}",
		"POST /me/memory-files/{fileID}/request-public")
	add(runRoute{tool: "memory.forget"}, "DELETE /me/memory-facts/{factID}", "POST /me/memory-files/{fileID}/trash")

	add(runRoute{tool: "calendar.read"}, "GET /me/calendar/range", "GET /me/calendar/changes")
	add(runRoute{tool: "calendar.availability"}, "GET /me/calendar/availability")
	add(runRoute{tool: "calendar.change"}, "POST /me/calendar/changes", "POST /me/calendar/events", "PATCH /me/calendar/events/{eventID}",
		"POST /me/calendar/events/{eventID}/trash", "POST /me/calendar/events/{eventID}/restore")
	add(runRoute{tool: "calendar.undo"}, "POST /me/calendar/changes/{changeID}/undo")
	add(runRoute{tool: "calendar.settings_get"}, "GET /me/calendar/settings")
	add(runRoute{tool: "calendar.settings_update"}, "PUT /me/calendar/settings")

	add(runRoute{tool: "bots.list"}, "GET /me/bots")
	add(runRoute{tool: "bots.get"}, "GET /me/bots/{botID}", "GET /me/bots/{botID}/usage")
	add(runRoute{tool: "bots.job_history"}, "GET /me/bots/{botID}/jobs", "GET /me/bots/{botID}/jobs/{jobID}",
		"GET /me/bots/exchanges", "GET /me/bots/exchanges/{exchangeID}",
		"GET /me/bot-groups/{groupID}/messages")
	add(runRoute{tool: "bots.ask"}, "POST /me/bots/exchanges/ask")
	add(runRoute{tool: "bots.delegate"}, "POST /me/bots/exchanges/delegate")
	add(runRoute{tool: "bots.job_stop"}, "POST /me/bots/{botID}/jobs/{jobID}/stop")
	add(runRoute{tool: "bots.groups_list"}, "GET /me/bot-groups", "GET /me/bot-groups/{groupID}")
	add(runRoute{tool: "bots.group_create"}, "POST /me/bot-groups")
	add(runRoute{tool: "bots.group_update"}, "PATCH /me/bot-groups/{groupID}")
	add(runRoute{tool: "bots.group_archive"}, "POST /me/bot-groups/{groupID}/archive")
	add(runRoute{tool: "pages.list"}, "GET /me/pages")
	add(runRoute{tool: "pages.get"}, "GET /me/pages/{pageID}")
	add(runRoute{tool: "pages.create"}, "POST /me/pages")
	add(runRoute{tool: "pages.update"}, "PATCH /me/pages/{pageID}")
	add(runRoute{tool: "pages.trash"}, "POST /me/pages/{pageID}/trash")
	add(runRoute{tool: "pages.restore"}, "POST /me/pages/{pageID}/restore")

	add(runRoute{tool: "workspaces.list"}, "GET /me/work-sync")
	add(runRoute{tool: "chats.list"}, "GET /me/agent-sessions", "GET /me/workspaces/{workspaceID}/threads",
		"GET /me/shared-build-chats")
	add(runRoute{tool: "chats.read"}, "GET /me/agent-sessions/{sessionID}/turns",
		"GET /me/shared-build-chats/{sessionID}/turns")
	add(runRoute{tool: "chats.shared_list"}, "GET /spaces/{spaceID}/shared-workspaces",
		"GET /spaces/{spaceID}/shared-workspaces/{workspaceID}/chats")
	add(runRoute{tool: "chats.shared_read"}, "GET /spaces/{spaceID}/shared-workspaces/{workspaceID}/chats/{chatID}/turns")
	add(runRoute{tool: "computers.list"}, "GET /me/devices")

	add(runRoute{job: true}, "PATCH /me/bots/{botID}/jobs/{jobID}", "PATCH /me/bots/{botID}/jobs/{jobID}/progress",
		"POST /me/bots/{botID}/jobs/{jobID}/complete", "POST /me/bots/{botID}/jobs/{jobID}/heartbeat",
		"POST /me/bots/{botID}/audit-log",
		"PATCH /me/bots/exchanges/{exchangeID}", "POST /me/bots/exchanges/{exchangeID}/cancel",
		"PATCH /me/bots/{botID}/mentions/{mentionID}", "POST /me/bot-groups/{groupID}/messages")
	return routes
}()

// RunPassRoutes lists what a run's pass opens, as "METHOD /pattern".
func RunPassRoutes() []string { return slices.Sorted(maps.Keys(runRoutes)) }

// findRunRoute asks the server's own router which route a request goes to, so a path can't look like one thing here and be
// another there.
func findRunRoute(r *http.Request) (runRoute, *chi.Context, bool) {
	server := chi.RouteContext(r.Context())
	if server == nil || server.Routes == nil {
		return runRoute{}, nil, false
	}
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	found := chi.NewRouteContext()
	pattern, versioned := strings.CutPrefix(server.Routes.Find(found, r.Method, path), "/v1")
	route, known := runRoutes[r.Method+" "+pattern]
	return route, found, versioned && known
}

// runPlaceParams are the parts of a path that name a place, or something in one.
var runPlaceParams = map[string]string{"conversationID": "channel", "messageID": "message", "teamID": "team", "taskID": "task",
	"commentID": "comment", "projectID": "project", "artifactID": "page", "threadID": "artifact_comment", "workspaceID": "workspace"}

// runPlaceFields are the parts of a body or a query that do.
var runPlaceFields = map[string]string{"conversation_id": "channel", "target_conversation_id": "channel", "conversation_ids": "channel",
	"action_alert_conversation_id": "channel", "reply_to_message_id": "message", "thread_root_id": "message", "root_message_id": "message",
	"message_id": "message",
	"team":       "team", "team_id": "team", "team_ids": "team", "task_id": "task", "parent_task_id": "task",
	"project": "project", "project_id": "project", "notebook_id": "page", "page_id": "page", "artifact_id": "page"}

// runRequestOf says what a request is about: its Space and every place it names, in its path, its query and its body.
func runRequestOf(w http.ResponseWriter, r *http.Request, route runRoute, found *chi.Context) (db.RunRequest, error) {
	req := db.RunRequest{Tool: route.tool, Rule: route.rule, Audience: route.audience, SpaceID: found.URLParam("spaceID"),
		Places: map[string][]string{}, Approval: r.Header.Get(RunApprovalHeader), Staging: route.staging}
	name := func(kind string, ids ...string) {
		for _, id := range ids {
			if id = strings.TrimSpace(id); id != "" {
				req.Places[kind] = append(req.Places[kind], id)
			}
		}
	}
	for i, param := range found.URLParams.Keys {
		if param != "spaceID" {
			req.Target = append(req.Target, found.URLParams.Values[i])
		}
	}
	for param, kind := range runPlaceParams {
		name(kind, found.URLParam(param))
	}
	for field, ids := range r.URL.Query() {
		if kind, known := runPlaceFields[field]; known {
			name(kind, ids...)
		}
	}
	if route.pageRule != "" && len(req.Places["page"]) > 0 {
		req.Rule = route.pageRule
	}
	if r.Method == http.MethodGet || r.Body == nil {
		return req, nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRunRequestBytes))
	if err != nil {
		return req, errInvalidJSON
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	refused, spaceInBody := strings.Fields(route.not), req.SpaceID == ""
	err = eachBodyField(raw, func(field string, value json.RawMessage) error {
		if slices.ContainsFunc(refused, func(not string) bool { return strings.EqualFold(not, field) }) {
			return errRunFieldRefused
		}
		if spaceInBody && strings.EqualFold(field, "space_id") {
			var id string
			if json.Unmarshal(value, &id) != nil || (req.SpaceID != "" && strings.TrimSpace(id) != req.SpaceID) {
				return errInvalidJSON
			}
			req.SpaceID = strings.TrimSpace(id)
			return nil
		}
		if route.trashes != "" && strings.EqualFold(field, "trashed") {
			req.Tool = route.trashes
		}
		if strings.EqualFold(field, "shared") {
			req.Shares = !bytes.Equal(value, []byte("false"))
		}
		for known, kind := range runPlaceFields {
			if strings.EqualFold(known, field) {
				ids, err := idsIn(value)
				if err != nil {
					return err
				}
				name(kind, ids...)
			}
		}
		return nil
	})
	return req, err
}

var errRunFieldRefused = errors.New("an agent can't send this")

// eachBodyField goes over the parts of a body one by one. A part that comes twice, or in other letters, is seen every
// time, because the handler may take either one. A part that is null isn't there.
func eachBodyField(raw []byte, see func(field string, value json.RawMessage) error) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return errInvalidJSON
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return errInvalidJSON
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return errInvalidJSON
		}
		if name, ok := field.(string); ok && !bytes.Equal(value, []byte("null")) {
			if err := see(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func idsIn(value json.RawMessage) ([]string, error) {
	var id string
	if json.Unmarshal(value, &id) == nil {
		return []string{id}, nil
	}
	var ids []string
	if json.Unmarshal(value, &ids) != nil {
		return nil, errInvalidJSON
	}
	return ids, nil
}
