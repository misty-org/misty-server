package spaces

import "math"

const (
	PermissionMessagesRead     = "messages.read"
	PermissionMessagesWrite    = "messages.write"
	PermissionAttachmentUpload = "attachments.upload"
	PermissionStorageViewOwn   = "storage.view_own_usage"
	PermissionArtifactsWrite   = "artifacts.write"
	PermissionArtifactsManage  = "artifacts.manage"
	PermissionTasksManage      = "tasks.manage"
	PermissionTeamsCreate      = "teams.create"
	PermissionSpaceInvite      = "space.invite"
	PermissionSpaceRename      = "space.rename"
	PermissionSpaceTransfer    = "space.transfer"
	PermissionSpaceDelete      = "space.delete"
	PermissionSpaceLeave       = "space.leave"
	PermissionMessagesReact    = "messages.react"
	PermissionMessagesPin      = "messages.pin"
	PermissionMentionEveryone  = "messages.mention_everyone"
	PermissionPollsManage      = "polls.manage"
	PermissionThreadsCreate    = "threads.create"
	PermissionThreadsManage    = "threads.manage"
	PermissionThreadsPrivate   = "threads.private"
	PermissionVoiceConnect     = "voice.connect"
	PermissionVoiceSpeak       = "voice.speak"
	PermissionVoiceVideo       = "voice.video"
	PermissionVoiceScreen      = "voice.screen"
	PermissionVoiceMute        = "voice.mute"
	PermissionVoiceMove        = "voice.move"
	PermissionVoiceDeafen      = "voice.deafen"
	PermissionDirectStart      = "direct.start"

	PermissionAdministrator    = "administrator"
	PermissionRolesManage      = "roles.manage"
	PermissionChannelsManage   = "channels.manage"
	PermissionChannelsArchive  = "channels.archive"
	PermissionAuditLogView     = "audit_log.view"
	PermissionAnalyticsView    = "analytics.view"
	PermissionEmojiManage      = "emoji.manage"
	PermissionMessagesManage   = "messages.manage"
	PermissionMembersRemove    = "members.remove"
	PermissionMembersBan       = "members.ban"
	PermissionMembersTimeout   = "members.timeout"
	PermissionAgentRulesManage = "agent_rules.manage"
)

const (
	UploadPurposeChatAttachment = "attachment"
	UploadPurposeArtifact       = "artifact"
)

const (
	DefaultChatAttachmentMaxFileBytes = int64(25 << 20)
)

func MaxUploadBytesForPurpose(purpose string) int64 {
	switch purpose {
	case UploadPurposeChatAttachment:
		return DefaultChatAttachmentMaxFileBytes
	case UploadPurposeArtifact:
		return math.MaxInt64
	default:
		return 0
	}
}

func UploadPurposePermission(purpose string) (string, bool) {
	switch purpose {
	case UploadPurposeChatAttachment:
		return PermissionAttachmentUpload, true
	case UploadPurposeArtifact:
		return PermissionArtifactsWrite, true
	default:
		return "", false
	}
}
