package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestJoinRequestsNameWhoWaitsAndWhoInvitedThem(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "join_request", 3)
	owner, joiner, member := people[0], people[1], people[2]
	space := createTestSpace(t, database, ctx, owner.ID, "Quiet room")
	if _, err := database.SetSpaceSecurity(ctx, owner.ID, space.ID, SpaceSecurity{ApproveJoins: true}); err != nil {
		t.Fatal(err)
	}
	invite, err := database.TestingInviteToSpace(ctx, owner.ID, space.ID, joiner.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, joiner.ID, invite.ID, true); !errors.Is(err, ErrSpaceJoinPending) {
		t.Fatalf("accepting = %v, want ErrSpaceJoinPending", err)
	}
	requests, err := database.SpaceJoinRequests(ctx, owner.ID, space.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("requests = %#v, want one", requests)
	}
	got := requests[0]
	if got.UserID != joiner.ID || got.Name != joiner.Username || got.InvitedByUserID != owner.ID ||
		got.InvitedByName != owner.Username || got.AvatarVersion != joiner.AvatarVersion {
		t.Fatalf("request = %#v, want %s invited by %s", got, joiner.Username, owner.Username)
	}
	if err := database.DecideSpaceJoin(ctx, owner.ID, space.ID, joiner.ID, true); err != nil {
		t.Fatal(err)
	}
	if requests, err := database.SpaceJoinRequests(ctx, owner.ID, space.ID); err != nil || len(requests) != 0 {
		t.Fatalf("after approving = %#v, %v, want none", requests, err)
	}
	if _, err := database.SpaceJoinRequests(ctx, member.ID, space.ID); err == nil {
		t.Fatal("someone outside the Space listed its join requests")
	}
}
