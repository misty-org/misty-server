package spaces

import (
	"reflect"
	"testing"
)

func TestDirectChatsHoldNoManagementAndGoQuietWhenReadOnly(t *testing.T) {
	got := PrivatePermissions(OwnerPermissions(), false).List()
	want := []string{PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
		PermissionThreadsCreate, PermissionMessagesPin,
		PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PrivatePermissions(direct, owner) = %v, want %v", got, want)
	}
	got = PrivatePermissions(OwnerPermissions(), true).List()
	want = []string{PermissionMessagesRead}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PrivatePermissions(direct, read only) = %v, want %v", got, want)
	}
	muted := BasePermissions([]Role{{IsDefault: true, Permissions: []string{PermissionDirectStart}}})
	if got := PrivatePermissions(muted, false); len(got) != 0 {
		t.Fatalf("without messages.read the Space's floor still holds: %v", got.List())
	}
}
