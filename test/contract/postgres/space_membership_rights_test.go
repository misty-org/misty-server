package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func isMember(t *testing.T, f rolesFixture, userID string) bool {
	t.Helper()
	return count(t, f.database, `SELECT count(*) FROM space_members WHERE space_id=$1 AND user_id=$2`, f.space.ID, userID) == 1
}

func TestModeratorsInviteAndRemoveButNeverTheOwner(t *testing.T) {
	f := newRolesFixture(t, "moderation")
	if _, err := f.database.InviteToSpaceWithToken(f.ctx, f.crew.ID, f.space.ID, "friend@example.com", "token-early"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member inviting error = %v, want ErrSpaceForbidden", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.crew.ID, f.space.ID, f.rest.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member removing error = %v, want ErrSpaceForbidden", err)
	}
	mods := f.role(t, "Mods", spaces.PermissionSpaceInvite, spaces.PermissionMembersRemove)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{mods.ID}); err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.InviteToSpaceWithToken(f.ctx, f.crew.ID, f.space.ID, "friend@example.com", "token-mod")
	if err != nil {
		t.Fatal(err)
	}
	if ids := pendingInviteIDs(t, f.database, f.ctx, f.owner.ID, f.space.ID); len(ids) != 1 || ids[0] != invite.ID {
		t.Fatalf("owner sees pending %v, want the moderator's invite", ids)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.crew.ID, f.space.ID, f.owner.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a moderator removing the owner error = %v, want ErrSpaceForbidden", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.crew.ID, f.space.ID, f.crew.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a moderator removing themselves error = %v, want ErrSpaceInvalid", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.crew.ID, f.space.ID, "nobody"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("removing a non-member error = %v, want ErrSpaceNotFound", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.crew.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if isMember(t, f, f.rest.ID) {
		t.Fatal("the removed member is still in the Space")
	}
	listed, err := f.database.ListSpaces(f.ctx, f.rest.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, space := range listed {
		if space.ID == f.space.ID {
			t.Fatal("the removed member still lists the Space")
		}
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.crew.ID); err != nil {
		t.Fatalf("the owner removing a moderator error = %v", err)
	}
}

func TestMembersLeaveButTheOwnerCannot(t *testing.T) {
	f := newRolesFixture(t, "leaving")
	if err := f.database.LeaveSpace(f.ctx, f.owner.ID, f.space.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("the owner leaving error = %v, want ErrSpaceInvalid", err)
	}
	outsider, err := f.database.CreateUserWithUsername("leaving_outsider", "leaving-outsider@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, outsider.ID, f.space.ID); err == nil {
		t.Fatal("an outsider left a Space they were never in")
	}
	if err := f.database.LeaveSpace(f.ctx, f.rest.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if isMember(t, f, f.rest.ID) || !isMember(t, f, f.crew.ID) {
		t.Fatal("leaving should take only the one who left")
	}
	if err := f.database.LeaveSpace(f.ctx, f.rest.ID, f.space.ID); err == nil {
		t.Fatal("leaving twice succeeded")
	}
	personal := personalSpace(t, f.database, f.ctx, f.crew.ID)
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, personal.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("leaving one's own Personal error = %v, want ErrSpaceInvalid", err)
	}
}
