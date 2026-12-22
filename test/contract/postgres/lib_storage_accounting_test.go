package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestLibOwnersWithASharedSpaceAllowanceShareUpToIt(t *testing.T) {
	f := newChannelsFixture(t, "lib-shared-allowance")
	one := int64(1)
	if err := f.database.SetAccountLimits(f.ctx, f.owner.ID, AccountLimits{SharedSpaces: &one}); err != nil {
		t.Fatal(err)
	}
	first := createTestSpace(t, f.database, f.ctx, f.owner.ID, "First shared")
	second := createTestSpace(t, f.database, f.ctx, f.owner.ID, "Second shared")
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.stranger.Email); !errors.Is(err, ErrSpaceLimit) {
		t.Fatalf("sharing past the allowance while another Space is shared = %v", err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.rest.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.stranger.Email)
	if err != nil {
		t.Fatalf("sharing the one allowed Space = %v", err)
	}
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, second.ID, f.crew.Email); !errors.Is(err, ErrSpaceLimit) {
		t.Fatalf("sharing a second Space while an invitation is out = %v", err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, f.stranger.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, first.ID, f.crew.Email); err != nil {
		t.Fatalf("inviting more people into the shared Space = %v", err)
	}
}
