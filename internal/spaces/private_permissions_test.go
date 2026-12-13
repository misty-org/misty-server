package spaces

import (
	"reflect"
	"testing"
)

func TestSingleChannelsAreTheirOwnersAndCarryNoCall(t *testing.T) {
	everyone := BasePermissions([]Role{{IsDefault: true, Permissions: DefaultEveryonePermissions()}})
	got := PrivatePermissions(everyone, AudienceSingle, true, false).List()
	want := []string{PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
		PermissionThreadsCreate, PermissionMessagesPin, PermissionMessagesManage, PermissionAgentsApprove, PermissionChannelsManage}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PrivatePermissions(single, owner) = %v, want %v", got, want)
	}
	if got := PrivatePermissions(everyone, AudienceSingle, false, false); got.Has(PermissionChannelsManage) || got.Has(PermissionAgentsApprove) {
		t.Fatalf("a Single's non-owner = %v; want none of the owner's", got.List())
	}
	muted := BasePermissions([]Role{{IsDefault: true, Permissions: []string{PermissionStudioView}}})
	if got := PrivatePermissions(muted, AudienceSingle, true, false); len(got) != 0 {
		t.Fatalf("without messages.read the Space's floor still holds: %v", got.List())
	}
}

func TestDirectChatsHoldNoManagementAndGoQuietWhenReadOnly(t *testing.T) {
	got := PrivatePermissions(OwnerPermissions(), AudienceDirect, true, false).List()
	want := []string{PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
		PermissionThreadsCreate, PermissionMessagesPin,
		PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PrivatePermissions(direct, owner) = %v, want %v", got, want)
	}
	got = PrivatePermissions(OwnerPermissions(), AudienceDirect, false, true).List()
	want = []string{PermissionMessagesRead}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PrivatePermissions(direct, read only) = %v, want %v", got, want)
	}
	if got := PrivatePermissions(OwnerPermissions(), AudienceSpace, true, false); len(got) != 0 {
		t.Fatalf("roles, not membership, decide a Space channel: %v", got.List())
	}
}

func TestNewPermissionsDefaultsAndChannelScope(t *testing.T) {
	everyone := permissionSetOf(DefaultEveryonePermissions())
	if !everyone.Has(PermissionChannelsCreateSingle) || !everyone.Has(PermissionDirectStart) || everyone.Has(PermissionAgentsApprove) {
		t.Fatalf("everyone = %v; want single channels and direct chats, not approving", everyone.List())
	}
	if !IsChannelPermission(PermissionAgentsApprove) || IsChannelPermission(PermissionDirectStart) || IsChannelPermission(PermissionChannelsCreateSingle) {
		t.Fatal("approving agent actions is set per channel; starting chats is Space-wide")
	}
	admin := BasePermissions([]Role{{Permissions: []string{PermissionAdministrator}}})
	if !admin.Has(PermissionAgentsApprove) || !admin.Has(PermissionDirectStart) || !admin.Has(PermissionChannelsCreateSingle) {
		t.Fatalf("administrator = %v; want every new permission", admin.List())
	}
	overwrites, ok := NormalizeOverwrites([]Overwrite{{RoleID: "r", Allow: []string{PermissionAgentsApprove}}})
	if !ok || len(overwrites) != 1 {
		t.Fatal("a channel override may allow approving agent actions")
	}
}
