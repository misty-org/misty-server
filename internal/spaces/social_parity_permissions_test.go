package spaces

import "testing"

func TestSocialParityNewPermissions(t *testing.T) {
	channelScoped := []string{
		PermissionMentionEveryone,
		PermissionPollsManage,
		PermissionThreadsManage,
		PermissionThreadsPrivate,
		PermissionVoiceMove,
		PermissionVoiceDeafen,
	}
	spaceScoped := []string{
		PermissionChannelsArchive,
		PermissionAuditLogView,
		PermissionAnalyticsView,
		PermissionEmojiManage,
		PermissionMembersBan,
		PermissionMembersTimeout,
	}
	allNew := append(append([]string{}, channelScoped...), spaceScoped...)

	everyone := BasePermissions([]Role{{ID: "everyone", IsDefault: true, Permissions: DefaultEveryonePermissions()}})
	owner := OwnerPermissions()
	admin := BasePermissions([]Role{{ID: "admin", Position: 2, Permissions: []string{PermissionAdministrator}}})

	for _, perm := range allNew {
		if everyone.Has(perm) {
			t.Errorf("everyone must not hold %s by default", perm)
		}
		if !IsAssignablePermission(perm) {
			t.Errorf("%s must be assignable to roles", perm)
		}
		if !owner.Has(perm) {
			t.Errorf("owner must hold %s", perm)
		}
		if !admin.Has(perm) {
			t.Errorf("administrator must hold %s", perm)
		}
	}

	for _, perm := range channelScoped {
		if !IsChannelPermission(perm) {
			t.Errorf("%s must be channel-overridable", perm)
		}
		roleBase := BasePermissions([]Role{
			{ID: "everyone", IsDefault: true, Permissions: DefaultEveryonePermissions()},
			{ID: "mod", Position: 2, Permissions: []string{perm}},
		})
		if !roleBase.Has(perm) {
			t.Errorf("role with %s should hold it", perm)
		}
		denied := ChannelPermissions(roleBase, "everyone", []string{"mod"}, "u1", []Overwrite{
			{RoleID: "mod", Deny: []string{perm}},
		})
		if denied.Has(perm) {
			t.Errorf("channel deny overwrite did not strip %s", perm)
		}
		noRead := ChannelPermissions(roleBase, "everyone", []string{"mod"}, "u1", []Overwrite{
			{RoleID: "everyone", Deny: []string{PermissionMessagesRead}},
		})
		if noRead.Has(perm) {
			t.Errorf("unreadable channel leaked %s", perm)
		}
	}

	for _, perm := range spaceScoped {
		if IsChannelPermission(perm) {
			t.Errorf("%s is space-scoped and must not be channel-overridable", perm)
		}
	}
}
