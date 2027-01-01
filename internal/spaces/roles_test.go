package spaces

import (
	"reflect"
	"testing"
)

func TestRoleHierarchy(t *testing.T) {
	if !CanManageRole(false, 3, 2) || CanManageRole(false, 3, 3) || CanManageRole(false, 3, 4) {
		t.Fatal("a member manages exactly the roles below their highest")
	}
	if !CanManageRole(true, 0, 99) {
		t.Fatal("the owner is above every role")
	}
	if CanRemoveMember(false, 3, false, 3) || !CanRemoveMember(false, 3, false, 2) {
		t.Fatal("a member removes exactly those whose highest role is below theirs")
	}
	if CanRemoveMember(true, 0, true, 0) || CanRemoveMember(false, 9, true, 0) {
		t.Fatal("nobody removes the owner")
	}
	before := map[string]int{"a": 1, "b": 2, "mine": 3, "top": 4}
	if !ReorderAllowed(false, 3, before, map[string]int{"a": 2, "b": 1, "mine": 3, "top": 4}) {
		t.Fatal("swapping two roles below the actor's highest was refused")
	}
	if ReorderAllowed(false, 3, before, map[string]int{"a": 3, "b": 2, "mine": 1, "top": 4}) {
		t.Fatal("a role was moved up to the actor's own position")
	}
	if !ReorderAllowed(true, 0, before, map[string]int{"a": 4, "b": 3, "mine": 2, "top": 1}) {
		t.Fatal("the owner may reorder everything")
	}
}

func TestNormalizeRolesAndOverwrites(t *testing.T) {
	if _, ok := NormalizeRoleName("  Everyone "); ok {
		t.Error("a second role passed for everyone")
	}
	if name, ok := NormalizeRoleName("  Moderator "); !ok || name != "Moderator" {
		t.Errorf("NormalizeRoleName = %q, %v", name, ok)
	}
	if color, ok := NormalizeRoleColor("#A0C4D4"); !ok || color != "#a0c4d4" {
		t.Errorf("NormalizeRoleColor = %q, %v", color, ok)
	}
	if _, ok := NormalizeRoleColor("red"); ok {
		t.Error("accepted a color that isn't #rrggbb")
	}
	for _, permission := range []string{PermissionSpaceDelete, PermissionSpaceTransfer, PermissionSpaceLeave, "messages.everything"} {
		if _, ok := NormalizeRolePermissions([]string{permission}); ok {
			t.Errorf("a role carried %s", permission)
		}
	}
	permissions, ok := NormalizeRolePermissions([]string{PermissionMessagesWrite, PermissionMessagesRead, PermissionMessagesWrite})
	if !ok || !reflect.DeepEqual(permissions, []string{PermissionMessagesRead, PermissionMessagesWrite}) {
		t.Errorf("NormalizeRolePermissions = %v, %v", permissions, ok)
	}
	for _, bad := range [][]Overwrite{
		{{RoleID: "a", Allow: []string{PermissionDirectStart}}},
		{{RoleID: "a", Allow: []string{PermissionMessagesRead}, Deny: []string{PermissionMessagesRead}}},
		{{RoleID: "a", Allow: []string{PermissionMessagesRead}}, {RoleID: "a", Deny: []string{PermissionMessagesWrite}}},
		{{RoleID: " ", Allow: []string{PermissionMessagesRead}}},
		{{RoleID: "a", UserID: "u", Allow: []string{PermissionMessagesRead}}},
		{{UserID: "u", Allow: []string{PermissionMessagesRead}}, {UserID: "u", Deny: []string{PermissionMessagesWrite}}},
		{{UserID: "u", Allow: []string{PermissionSpaceRename}}},
	} {
		if _, ok := NormalizeOverwrites(bad); ok {
			t.Errorf("NormalizeOverwrites accepted %#v", bad)
		}
	}
	got, ok := NormalizeOverwrites([]Overwrite{{RoleID: "a"}, {RoleID: "b", Deny: []string{PermissionMessagesRead}}})
	if !ok || len(got) != 1 || got[0].RoleID != "b" || len(got[0].Allow) != 0 {
		t.Errorf("NormalizeOverwrites = %#v, %v, want only b's", got, ok)
	}
	got, ok = NormalizeOverwrites([]Overwrite{{RoleID: "u", Allow: []string{PermissionMessagesRead}},
		{UserID: " u ", Deny: []string{PermissionVoiceSpeak}}})
	if !ok || len(got) != 2 || got[1].UserID != "u" || got[1].RoleID != "" || !reflect.DeepEqual(got[1].Deny, []string{PermissionVoiceSpeak}) {
		t.Errorf("NormalizeOverwrites with a member = %#v, %v, want a role's and a member's", got, ok)
	}
}

func TestOnlyWhatChangedCounts(t *testing.T) {
	read, manage := []string{PermissionMessagesRead}, []string{PermissionMessagesManage}
	if got := Changed(append(manage, read...), manage); !reflect.DeepEqual(got, read) {
		t.Errorf("Changed = %v, want only what was taken away", got)
	}
	before := []Overwrite{{RoleID: "ana", Deny: manage}}
	for _, c := range []struct {
		name  string
		after []Overwrite
		want  []string
	}{
		{"the same", before, []string{}},
		{"cleared", nil, manage},
		{"more denied", []Overwrite{{RoleID: "ana", Deny: append(manage, read...)}}, read},
		{"a person with the role's ID", append(before, Overwrite{UserID: "ana", Allow: manage}), manage},
	} {
		if got := OverwritesChanged(before, c.after); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: OverwritesChanged = %v, want %v", c.name, got, c.want)
		}
	}
}
