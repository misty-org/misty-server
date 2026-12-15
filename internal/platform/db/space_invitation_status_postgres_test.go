package db_test

import (
	"errors"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestConsumedSpaceInvitationStatus(t *testing.T) {
	repo := testkit.OpenDatabase(t)
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner, err := repo.CreateUserWithUsername("hostinv", "owner@example.test", "password123")
	check(err)
	guest, err := repo.CreateUserWithUsername("guestinv", "guest@example.test", "password123")
	check(err)
	space, err := repo.TestingCreateSpace(ctx, owner.ID, "For friends")
	check(err)
	_, err = repo.SetSpaceSecurity(ctx, owner.ID, space.ID, db.SpaceSecurity{ApproveJoins: true})
	check(err)
	hidden := func(user, token string) {
		t.Helper()
		status, err := repo.ConsumedInvitationStatus(ctx, user, token)
		if !errors.Is(err, db.ErrSpaceInviteNotFound) || status != (db.InvitationStatus{}) {
			t.Fatalf("unexpected status %+v %v", status, err)
		}
	}
	verify := func(token, state, id string) {
		t.Helper()
		result, err := repo.ConsumedInvitationStatus(ctx, guest.ID, token)
		if err != nil || result.State != state || result.SpaceID != id {
			t.Fatalf("%s wants %s, got %+v %v", token, state, result, err)
		}
		hidden(owner.ID, token)
		if _, err = repo.SpaceInvitationPreview(ctx, token); !errors.Is(err, db.ErrSpaceInviteNotFound) {
			t.Fatalf("public consumed preview: %v", err)
		}
	}
	invite := func(token string) {
		t.Helper()
		_, err := repo.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, "guestinv", token)
		check(err)
		hidden(guest.ID, token)
		_, err = repo.RespondToSpaceInviteToken(ctx, guest.ID, token, true)
		if !errors.Is(err, db.ErrSpaceJoinPending) {
			t.Fatalf("expected pending, got %v", err)
		}
		verify(token, "pending", "")
	}
	invite("first")
	check(repo.DecideSpaceJoin(ctx, owner.ID, space.ID, guest.ID, false))
	verify("first", "denied", "")
	invite("second")
	check(repo.DecideSpaceJoin(ctx, owner.ID, space.ID, guest.ID, true))
	verify("first", "denied", "")
	verify("second", "joined", space.ID)
	check(repo.Block(ctx, guest.ID, owner.ID))
	hidden(guest.ID, "second")
	check(repo.Unblock(ctx, guest.ID, owner.ID))
	verify("second", "joined", space.ID)
	check(repo.LeaveSpace(ctx, guest.ID, space.ID))
	hidden(guest.ID, "second")
	_, err = repo.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, "guestinv", "third")
	check(err)
	check(repo.Block(ctx, owner.ID, guest.ID))
	if _, err = repo.SpaceInvitationPreview(ctx, "third"); !errors.Is(err, db.ErrSpaceInviteNotFound) {
		t.Fatalf("blocked preview: %v", err)
	}
	if _, err = repo.RespondToSpaceInviteToken(ctx, guest.ID, "third", true); !errors.Is(err, db.ErrSpaceInviteNotFound) {
		t.Fatalf("blocked redemption: %v", err)
	}
}
