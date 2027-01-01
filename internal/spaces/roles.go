package spaces

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	DefaultRoleName  = "everyone"
	MaxRoleNameRunes = 64
	MaxRolesPerSpace = 250
)

type Overwrite struct {
	RoleID string
	UserID string
	Allow  []string
	Deny   []string
}

type PermissionSet map[string]bool

func (s PermissionSet) List() []string {
	out := []string{}
	for _, permission := range allPermissions {
		if s[permission] {
			out = append(out, permission)
		}
	}
	return out
}

func permissionSetOf(values []string) PermissionSet {
	out := make(PermissionSet, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

var allPermissions = []string{
	PermissionAdministrator,
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact, PermissionMentionEveryone,
	PermissionThreadsCreate, PermissionThreadsManage, PermissionThreadsPrivate, PermissionMessagesPin, PermissionMessagesManage, PermissionPollsManage,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen, PermissionVoiceMute, PermissionVoiceMove, PermissionVoiceDeafen,
	PermissionStorageViewOwn,
	PermissionArtifactsWrite, PermissionArtifactsManage, PermissionTasksManage,
	PermissionDirectStart,
	PermissionTeamsCreate, PermissionChannelsManage, PermissionChannelsArchive, PermissionAuditLogView, PermissionAnalyticsView, PermissionEmojiManage, PermissionRolesManage, PermissionAgentRulesManage,
	PermissionMembersRemove, PermissionMembersBan, PermissionMembersTimeout,
	PermissionSpaceInvite, PermissionSpaceRename, PermissionSpaceLeave,
	PermissionSpaceTransfer, PermissionSpaceDelete,
}

var channelPermissions = []string{
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact, PermissionMentionEveryone,
	PermissionThreadsCreate, PermissionThreadsManage, PermissionThreadsPrivate, PermissionMessagesPin, PermissionMessagesManage, PermissionPollsManage,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen, PermissionVoiceMute, PermissionVoiceMove, PermissionVoiceDeafen,
}

var defaultEveryonePermissions = []string{
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload,
	PermissionStorageViewOwn,
	PermissionArtifactsWrite,
	PermissionMessagesReact, PermissionThreadsCreate,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen,
	PermissionDirectStart,
}

func AllPermissions() []string { return append([]string(nil), allPermissions...) }

func DefaultEveryonePermissions() []string {
	return append([]string(nil), defaultEveryonePermissions...)
}

func IsChannelPermission(permission string) bool {
	for _, candidate := range channelPermissions {
		if candidate == permission {
			return true
		}
	}
	return false
}

func IsOwnerOnlyPermission(permission string) bool {
	return permission == PermissionSpaceTransfer || permission == PermissionSpaceDelete
}

func IsAssignablePermission(permission string) bool {
	if IsOwnerOnlyPermission(permission) || permission == PermissionSpaceLeave {
		return false
	}
	for _, candidate := range allPermissions {
		if candidate == permission {
			return true
		}
	}
	return false
}

// OwnerPermissions is everything but leaving: an owner hands the Space over first.
func OwnerPermissions() []string {
	out := permissionSetOf(allPermissions)
	delete(out, PermissionSpaceLeave)
	return out.List()
}

const (
	AudienceSpace  = "space"
	AudienceDirect = "direct"
)

func CanManageRole(actorIsOwner bool, actorHighest, rolePosition int) bool {
	return actorIsOwner || rolePosition < actorHighest
}

func CanRemoveMember(actorIsOwner bool, actorHighest int, targetIsOwner bool, targetHighest int) bool {
	if targetIsOwner {
		return false
	}
	return actorIsOwner || targetHighest < actorHighest
}

// Changed is every permission that is in only one of the two lists.
func Changed(before, after []string) []string {
	old, next, out := permissionSetOf(before), permissionSetOf(after), PermissionSet{}
	for _, permission := range allPermissions {
		out[permission] = old[permission] != next[permission]
	}
	return out.List()
}

// OverwritesChanged is every permission that some role or person is given, or is no longer given, by one of two lists.
func OverwritesChanged(before, after []Overwrite) []string {
	old, next, out := overwritesByTarget(before), overwritesByTarget(after), PermissionSet{}
	for _, overwrite := range slices.Concat(before, after) {
		was, now := old[overwriteKey(overwrite)], next[overwriteKey(overwrite)]
		for _, permission := range append(Changed(was.Allow, now.Allow), Changed(was.Deny, now.Deny)...) {
			out[permission] = true
		}
	}
	return out.List()
}

func overwriteKey(overwrite Overwrite) string {
	if overwrite.UserID != "" {
		return "user:" + overwrite.UserID
	}
	return "role:" + overwrite.RoleID
}

func overwritesByTarget(overwrites []Overwrite) map[string]Overwrite {
	out := make(map[string]Overwrite, len(overwrites))
	for _, overwrite := range overwrites {
		out[overwriteKey(overwrite)] = overwrite
	}
	return out
}

func ReorderAllowed(actorIsOwner bool, actorHighest int, before, after map[string]int) bool {
	if actorIsOwner {
		return true
	}
	for roleID, previous := range before {
		next, ok := after[roleID]
		if !ok {
			return false
		}
		if (previous >= actorHighest || next >= actorHighest) && previous != next {
			return false
		}
	}
	return true
}

var roleColorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)

func NormalizeRoleName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	length := utf8.RuneCountInString(name)
	return name, length >= 1 && length <= MaxRoleNameRunes && !strings.EqualFold(name, DefaultRoleName)
}

func NormalizeRoleColor(color string) (string, bool) {
	color = strings.ToLower(strings.TrimSpace(color))
	return color, color == "" || roleColorPattern.MatchString(color)
}

func NormalizeRolePermissions(permissions []string) ([]string, bool) {
	set := PermissionSet{}
	for _, permission := range permissions {
		if !IsAssignablePermission(permission) {
			return nil, false
		}
		set[permission] = true
	}
	return set.List(), true
}

func NormalizeOverwrites(overwrites []Overwrite) ([]Overwrite, bool) {
	out := make([]Overwrite, 0, len(overwrites))
	seen := map[string]bool{}
	for _, overwrite := range overwrites {
		roleID, userID := strings.TrimSpace(overwrite.RoleID), strings.TrimSpace(overwrite.UserID)
		if (roleID == "") == (userID == "") {
			return nil, false
		}
		key := overwriteKey(Overwrite{RoleID: roleID, UserID: userID})
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		allow, deny := PermissionSet{}, PermissionSet{}
		for _, permission := range overwrite.Allow {
			if !IsChannelPermission(permission) {
				return nil, false
			}
			allow[permission] = true
		}
		for _, permission := range overwrite.Deny {
			if !IsChannelPermission(permission) || allow[permission] {
				return nil, false
			}
			deny[permission] = true
		}
		if len(allow) == 0 && len(deny) == 0 {
			continue
		}
		out = append(out, Overwrite{RoleID: roleID, UserID: userID, Allow: allow.List(), Deny: deny.List()})
	}
	return out, true
}
