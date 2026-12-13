package spaces

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	DefaultRoleName  = "everyone"
	MaxRoleNameRunes = 64
	MaxRolesPerSpace = 250
)

type Role struct {
	ID          string
	Position    int
	Permissions []string
	IsDefault   bool
}

type Overwrite struct {
	RoleID string
	UserID string
	Allow  []string
	Deny   []string
}

type PermissionSet map[string]bool

func (s PermissionSet) Has(permission string) bool { return s[permission] }

func (s PermissionSet) List() []string {
	out := []string{}
	for _, permission := range allPermissions {
		if s[permission] {
			out = append(out, permission)
		}
	}
	return out
}

func (s PermissionSet) clone() PermissionSet {
	out := make(PermissionSet, len(s))
	for permission, held := range s {
		if held {
			out[permission] = true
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
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
	PermissionThreadsCreate, PermissionMessagesPin, PermissionMessagesManage,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen, PermissionVoiceMute,
	PermissionAgentsApprove, PermissionStorageViewOwn, PermissionStudioView,
	PermissionArtifactsWrite, PermissionArtifactsManage, PermissionTasksManage, PermissionAgentsMake,
	PermissionChannelsCreateSingle, PermissionDirectStart,
	PermissionProjectsCreate, PermissionAskRun, PermissionIntegrationsManage, PermissionChannelsManage, PermissionRolesManage,
	PermissionMembersRemove, PermissionSpaceInvite, PermissionSpaceRename, PermissionSpaceLeave,
	PermissionSpaceTransfer, PermissionSpaceDelete,
}

var channelPermissions = []string{
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
	PermissionThreadsCreate, PermissionMessagesPin, PermissionMessagesManage,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen, PermissionVoiceMute,
	PermissionAgentsApprove,
}

var defaultEveryonePermissions = []string{
	PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload,
	PermissionStorageViewOwn, PermissionStudioView, PermissionAskRun,
	PermissionArtifactsWrite, PermissionAgentsMake,
	PermissionMessagesReact, PermissionThreadsCreate,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen,
	PermissionChannelsCreateSingle, PermissionDirectStart,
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

func OwnerPermissions() PermissionSet {
	out := permissionSetOf(allPermissions)
	delete(out, PermissionSpaceLeave)
	return out
}

func BasePermissions(roles []Role) PermissionSet {
	out := PermissionSet{}
	for _, role := range roles {
		for _, permission := range role.Permissions {
			if IsAssignablePermission(permission) {
				out[permission] = true
			}
		}
	}
	if out[PermissionAdministrator] {
		for _, permission := range allPermissions {
			if !IsOwnerOnlyPermission(permission) {
				out[permission] = true
			}
		}
	}
	out[PermissionSpaceLeave] = true
	return out
}

func ChannelPermissions(base PermissionSet, everyoneRoleID string, memberRoleIDs []string, userID string, overwrites []Overwrite) PermissionSet {
	out := base.clone()
	if base[PermissionAdministrator] {
		return out
	}
	byRole := make(map[string]Overwrite, len(overwrites))
	var own *Overwrite
	for index, overwrite := range overwrites {
		if overwrite.UserID != "" {
			if userID != "" && overwrite.UserID == userID {
				own = &overwrites[index]
			}
			continue
		}
		byRole[overwrite.RoleID] = overwrite
	}
	if overwrite, ok := byRole[everyoneRoleID]; ok && everyoneRoleID != "" {
		applyOverwrite(out, overwrite.Deny, overwrite.Allow)
	}
	var allow, deny []string
	for _, roleID := range memberRoleIDs {
		if overwrite, ok := byRole[roleID]; ok && roleID != everyoneRoleID {
			allow = append(allow, overwrite.Allow...)
			deny = append(deny, overwrite.Deny...)
		}
	}
	applyOverwrite(out, deny, allow)
	if own != nil {
		applyOverwrite(out, own.Deny, own.Allow)
	}
	if !out[PermissionMessagesRead] {
		for _, permission := range channelPermissions {
			delete(out, permission)
		}
	}
	return out
}

func applyOverwrite(set PermissionSet, deny, allow []string) {
	for _, permission := range deny {
		if IsChannelPermission(permission) {
			delete(set, permission)
		}
	}
	for _, permission := range allow {
		if IsChannelPermission(permission) {
			set[permission] = true
		}
	}
}

const (
	AudienceSpace  = "space"
	AudienceSingle = "single"
	AudienceDirect = "direct"
)

var voicePermissions = []string{
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen, PermissionVoiceMute,
}

var singleOwnerPermissions = []string{
	PermissionChannelsManage, PermissionMessagesManage, PermissionMessagesPin, PermissionThreadsCreate, PermissionAgentsApprove,
}

var writePermissions = []string{
	PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact, PermissionThreadsCreate, PermissionMessagesPin,
	PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen,
}

func PrivatePermissions(base PermissionSet, audience string, owner, readOnly bool) PermissionSet {
	out := PermissionSet{}
	for _, permission := range channelPermissions {
		if base[permission] {
			out[permission] = true
		}
	}
	delete(out, PermissionChannelsManage)
	delete(out, PermissionAgentsApprove)
	delete(out, PermissionVoiceMute)
	switch audience {
	case AudienceSingle:
		for _, permission := range voicePermissions {
			delete(out, permission)
		}
		if owner {
			for _, permission := range singleOwnerPermissions {
				out[permission] = true
			}
		}
	case AudienceDirect:
		delete(out, PermissionMessagesManage)
		if readOnly {
			for _, permission := range writePermissions {
				delete(out, permission)
			}
		}
	default:
		return PermissionSet{}
	}
	if !out[PermissionMessagesRead] {
		return PermissionSet{}
	}
	return out
}

func HighestPosition(roles []Role) int {
	highest := 0
	for _, role := range roles {
		if role.Position > highest {
			highest = role.Position
		}
	}
	return highest
}

func CanManageRole(actorIsOwner bool, actorHighest, rolePosition int) bool {
	return actorIsOwner || rolePosition < actorHighest
}

func CanRemoveMember(actorIsOwner bool, actorHighest int, targetIsOwner bool, targetHighest int) bool {
	if targetIsOwner {
		return false
	}
	return actorIsOwner || targetHighest < actorHighest
}

func HoldsChanges(actor PermissionSet, before, after []string) bool {
	old, next := permissionSetOf(before), permissionSetOf(after)
	for permission := range next {
		if !old[permission] && !actor[permission] {
			return false
		}
	}
	for permission := range old {
		if !next[permission] && !actor[permission] {
			return false
		}
	}
	return true
}

func OverwriteChangesHeld(actor PermissionSet, before, after []Overwrite) bool {
	old, next := overwritesByTarget(before), overwritesByTarget(after)
	for key := range next {
		if _, ok := old[key]; !ok {
			old[key] = Overwrite{}
		}
	}
	for key, previous := range old {
		changed := next[key]
		if !HoldsChanges(actor, previous.Allow, changed.Allow) || !HoldsChanges(actor, previous.Deny, changed.Deny) {
			return false
		}
	}
	return true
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
		if IsRetiredPermission(permission) {
			continue
		}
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
