package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func TestAdminASpaceHoldsNoMoreThanItsRoleLimit(t *testing.T) {
	f := newRolesFixture(t, "admin-role-limit")
	f.everyone(t)
	exec(t, f.database, `INSERT INTO space_roles(space_id,name,position,permissions)
		SELECT $1,'Filler '||i,i,'{}' FROM generate_series(1,$2::int) i`, f.space.ID, spaces.MaxRolesPerSpace-2)
	last := f.role(t, "Last one")
	if last.Position != 1 {
		t.Fatalf("the newest role sits at %d, want 1", last.Position)
	}
	name, none := "One too many", []string{}
	if _, err := f.database.CreateSpaceRole(f.ctx, f.owner.ID, f.space.ID, SpaceRoleInput{Name: &name, Permissions: &none}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a role past the limit = %v, want ErrSpaceInvalid", err)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_roles WHERE space_id=$1`, f.space.ID); got != spaces.MaxRolesPerSpace {
		t.Fatalf("roles = %d, want %d", got, spaces.MaxRolesPerSpace)
	}
}

func TestAdminRolesChangeTheirLookButTheEveryoneRoleKeepsItsOwn(t *testing.T) {
	f := newRolesFixture(t, "admin-role-look")
	role := f.role(t, "Crew")
	on := true
	updated, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, role.ID, SpaceRoleInput{Hoist: &on, Mentionable: &on})
	if err != nil || !updated.Hoist || !updated.Mentionable {
		t.Fatalf("hoisting and mentioning a role = %#v, %v", updated, err)
	}
	everyone := f.everyone(t)
	flipped := !everyone.Mentionable
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Mentionable: &flipped}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("making the everyone role mentionable = %v, want ErrSpaceInvalid", err)
	}
	same := everyone.Mentionable
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Mentionable: &same}); err != nil {
		t.Fatalf("restating the everyone role's mention = %v", err)
	}
	unknown := []string{"launch.missiles"}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, role.ID, SpaceRoleInput{Permissions: &unknown}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unknown permission = %v, want ErrSpaceInvalid", err)
	}
	roles, err := f.database.SpaceRoles(f.ctx, f.crew.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, listed := range roles {
		if listed.ID == role.ID && (len(listed.Permissions) != 0 || !listed.Hoist || !listed.Mentionable) {
			t.Fatalf("the role after a refused change = %#v", listed)
		}
		if listed.IsDefault && listed.Mentionable != everyone.Mentionable {
			t.Fatalf("the everyone role changed: %#v", listed)
		}
	}
}

func TestAdminReorderingNamesEveryRoleExactlyOnce(t *testing.T) {
	f := newRolesFixture(t, "admin-role-order")
	first := f.role(t, "First")
	second := f.role(t, "Second")
	for name, order := range map[string][]string{
		"an unknown role":       {first.ID, second.ID, "00000000-0000-0000-0000-000000000000"},
		"the everyone role":     {first.ID, second.ID, f.everyone(t).ID},
		"a role twice":          {first.ID, first.ID},
		"a role left out":       {second.ID},
		"another space's roles": {first.ID, adminRoleElsewhere(t, f)},
	} {
		if _, err := f.database.ReorderSpaceRoles(f.ctx, f.owner.ID, f.space.ID, order); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("reordering with %s = %v, want ErrSpaceInvalid", name, err)
		}
	}
	reordered, err := f.database.ReorderSpaceRoles(f.ctx, f.owner.ID, f.space.ID, []string{second.ID, first.ID})
	if err != nil {
		t.Fatal(err)
	}
	if ids := roleIDs(reordered); !slices.Equal(ids[:2], []string{second.ID, first.ID}) {
		t.Fatalf("order = %v, want Second then First", ids)
	}
}

func adminRoleElsewhere(t *testing.T, f rolesFixture) string {
	t.Helper()
	other := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Elsewhere")
	name, none := "Elsewhere", []string{}
	role, err := f.database.CreateSpaceRole(f.ctx, f.owner.ID, other.ID, SpaceRoleInput{Name: &name, Permissions: &none})
	if err != nil {
		t.Fatal(err)
	}
	return role.ID
}

func TestAdminTakingARoleAwayNeedsThePermissionsItCarries(t *testing.T) {
	f := newRolesFixture(t, "admin-role-take")
	manager := f.role(t, "Managers", spaces.PermissionRolesManage)
	moderator := f.role(t, "Moderators", spaces.PermissionMessagesManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{manager.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{moderator.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.crew.ID, f.space.ID, f.rest.ID, nil); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a manager without messages.manage taking it away = %v, want ErrSpaceForbidden", err)
	}
	if got := roleIDsOf(t, f, f.rest.ID); !slices.Equal(got, []string{moderator.ID}) {
		t.Fatalf("rest's roles = %v, want the moderator role kept", got)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.crew.ID, f.space.ID, "no-such-member", nil); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("roles for someone outside the Space = %v, want ErrSpaceNotFound", err)
	}
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, nil); err != nil {
		t.Fatalf("the owner taking the role away = %v", err)
	}
	if got := roleIDsOf(t, f, f.rest.ID); len(got) != 0 {
		t.Fatalf("rest's roles = %v, want none", got)
	}
}
