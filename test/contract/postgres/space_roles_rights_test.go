package db

import (
	"errors"
	"slices"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func roleIDs(roles []SpaceRole) []string {
	out := []string{}
	for _, role := range roles {
		if !role.IsDefault {
			out = append(out, role.ID)
		}
	}
	return out
}

func memberUpdatedEvents(t *testing.T, f rolesFixture, after int64, memberID string) int {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.owner.ID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event.EventType == "member.updated" && event.EntityID == memberID {
			count++
		}
	}
	return count
}

func TestTheEveryoneRoleKeepsItsLookAndCannotBeDeleted(t *testing.T) {
	f := newRolesFixture(t, "roles-default")
	everyone := f.everyone(t)
	rename, recolor, hoist := "Folks", "#a0c4d4", true
	for name, input := range map[string]SpaceRoleInput{
		"rename":  {Name: &rename},
		"recolor": {Color: &recolor},
		"hoist":   {Hoist: &hoist},
	} {
		if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, input); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("%s of the everyone role error = %v, want ErrSpaceInvalid", name, err)
		}
	}
	if err := f.database.DeleteSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting the everyone role error = %v, want ErrSpaceInvalid", err)
	}
	same := everyone.Name
	granted := append(everyone.Permissions, spaces.PermissionSpaceInvite)
	updated, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Name: &same, Permissions: &granted})
	if err != nil || !slices.Contains(updated.Permissions, spaces.PermissionSpaceInvite) {
		t.Fatalf("granting everyone an invite = %#v, %v", updated, err)
	}
	if err := f.database.RequireSpacePermission(f.ctx, f.rest.ID, f.space.ID, spaces.PermissionSpaceInvite); err != nil {
		t.Fatalf("a plain member lacks a permission everyone holds: %v", err)
	}
}

func TestOnlyRoleManagersShapeRolesAndNeverBeyondTheirOwnPermissions(t *testing.T) {
	f := newRolesFixture(t, "roles-managers")
	stranger, err := f.database.CreateUser("roles-managers-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	name := "Helpers"
	if _, err := f.database.CreateSpaceRole(f.ctx, f.rest.ID, f.space.ID, SpaceRoleInput{Name: &name}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member without roles.manage made a role: %v", err)
	}
	if _, err := f.database.SpaceRoles(f.ctx, stranger.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the Space's roles: %v", err)
	}
	if _, err := f.database.CreateSpaceRole(f.ctx, f.owner.ID, f.space.ID, SpaceRoleInput{}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a role with no name error = %v, want ErrSpaceInvalid", err)
	}
	bogus := []string{"not.a.permission"}
	if _, err := f.database.CreateSpaceRole(f.ctx, f.owner.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &bogus}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a role with an unknown permission error = %v, want ErrSpaceInvalid", err)
	}
	manager := f.role(t, "Manager", spaces.PermissionRolesManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{manager.ID}); err != nil {
		t.Fatal(err)
	}
	wide := []string{spaces.PermissionMembersRemove}
	if _, err := f.database.CreateSpaceRole(f.ctx, f.crew.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &wide}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager made a role with a permission it lacks: %v", err)
	}
	helpers, err := f.database.CreateSpaceRole(f.ctx, f.crew.ID, f.space.ID, SpaceRoleInput{Name: &name})
	if err != nil || helpers.Position != 1 {
		t.Fatalf("a manager's new role = %#v, %v, want the lowest place", helpers, err)
	}
	remover := f.role(t, "Remover", spaces.PermissionMembersRemove)
	roles, err := f.database.ReorderSpaceRoles(f.ctx, f.owner.ID, f.space.ID, []string{manager.ID, remover.ID, helpers.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := roleIDs(roles); !slices.Equal(got, []string{manager.ID, remover.ID, helpers.ID}) && !slices.Equal(got, []string{helpers.ID, remover.ID, manager.ID}) {
		t.Fatalf("roles after reorder = %v", got)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.crew.ID, f.space.ID, f.rest.ID, []string{remover.ID}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager handed out a permission it lacks: %v", err)
	}
	if err := f.database.DeleteSpaceRole(f.ctx, f.crew.ID, f.space.ID, manager.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager deleted its own top role: %v", err)
	}
	if err := f.database.DeleteSpaceRole(f.ctx, f.rest.ID, f.space.ID, helpers.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member deleted a role: %v", err)
	}
	if err := f.database.DeleteSpaceRole(f.ctx, f.owner.ID, f.space.ID, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleting a missing role error = %v, want ErrSpaceNotFound", err)
	}
}

func TestMemberRolesChangeOnlyWhenTheyDifferAndGoWithTheirRole(t *testing.T) {
	f := newRolesFixture(t, "roles-assign")
	stranger, err := f.database.CreateUser("roles-assign-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	crew := f.role(t, "Crew", spaces.PermissionSpaceRename)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{"no-such-role"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unknown role error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, stranger.ID, []string{crew.ID}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("giving a stranger a role error = %v, want ErrSpaceNotFound", err)
	}
	cursor := f.lastEventID(t, f.owner.ID)
	member, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{" " + crew.ID + " "})
	if err != nil || !slices.Equal(member.RoleIDs, []string{crew.ID}) {
		t.Fatalf("SetSpaceMemberRoles = %#v, %v", member, err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{crew.ID}); err != nil {
		t.Fatal(err)
	}
	if got := memberUpdatedEvents(t, f, cursor, f.rest.ID); got != 1 {
		t.Fatalf("member.updated events = %d, want one for the one real change", got)
	}
	renamed, err := f.database.RenameSpace(f.ctx, f.rest.ID, f.space.ID, "  Crew HQ  ")
	if err != nil || renamed.Name != "Crew HQ" {
		t.Fatalf("a member whose role may rename = %#v, %v", renamed, err)
	}
	if err := f.database.DeleteSpaceRole(f.ctx, f.owner.ID, f.space.ID, crew.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RenameSpace(f.ctx, f.rest.ID, f.space.ID, "Mine now"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member kept a deleted role's permission: %v", err)
	}
	members, err := f.database.SpaceMembers(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if len(m.RoleIDs) != 0 {
			t.Fatalf("%s still holds %v after its role went", m.Name, m.RoleIDs)
		}
	}
}

func TestRenamingAndDeletingASpaceBelongToItsOwner(t *testing.T) {
	f := newRolesFixture(t, "spaces-owner")
	stranger, err := f.database.CreateUser("spaces-owner-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RenameSpace(f.ctx, f.rest.ID, f.space.ID, "Taken"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member renamed the Space: %v", err)
	}
	if _, err := f.database.RenameSpace(f.ctx, stranger.ID, f.space.ID, "Taken"); err == nil {
		t.Fatal("a stranger renamed the Space")
	}
	if _, err := f.database.RenameSpace(f.ctx, f.owner.ID, f.space.ID, strings.Repeat("a", 65)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a 65-character name error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := f.database.RenameSpace(f.ctx, f.owner.ID, f.space.ID, "   "); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a blank name error = %v, want ErrSpaceInvalid", err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.crew.ID, f.space.ID, f.space.Name); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member deleted the Space: %v", err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, "wrong name"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting without the Space's name error = %v, want ErrSpaceInvalid", err)
	}
	personal := personalSpace(t, f.database, f.ctx, f.owner.ID)
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, personal.ID, personal.Name); !errors.Is(err, ErrDefaultSpaceProtected) {
		t.Fatalf("deleting Personal error = %v, want ErrDefaultSpaceProtected", err)
	}
	if err := f.database.DeleteSpace(f.ctx, f.owner.ID, f.space.ID, f.space.Name); err != nil {
		t.Fatalf("DeleteSpace(owner) error = %v", err)
	}
	for _, user := range []*User{f.owner, f.crew, f.rest} {
		listed, err := f.database.ListSpaces(f.ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, space := range listed {
			if space.ID == f.space.ID {
				t.Fatalf("%s still lists the deleted Space", user.Email)
			}
		}
	}
	if _, err := f.database.SpaceByID(f.ctx, f.owner.ID, f.space.ID); err == nil {
		t.Fatal("the deleted Space still opens for its owner")
	}
}
