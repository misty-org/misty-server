package db

import (
	"context"
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAJoinRequestReachesTheSpacesModeratorsLive(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "join_request_live", 3)
	owner, joiner, member := people[0], people[1], people[2]
	space := createTestSpace(t, database, ctx, owner.ID, "Door")
	join(t, database, ctx, owner.ID, space.ID, member)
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
	seen := func(eventType string) []string {
		t.Helper()
		var id int64
		if err := database.Conn.QueryRow(`SELECT id FROM space_events WHERE space_id=$1 AND event_type=$2 AND entity_id=$3 ORDER BY id DESC LIMIT 1`,
			space.ID, eventType, joiner.ID).Scan(&id); err != nil {
			t.Fatalf("no %s event: %v", eventType, err)
		}
		events, err := database.LiveEvents(ctx, []int64{id}, func(string) bool { return true })
		if err != nil || len(events) != 1 || events[0].Event.EventType != eventType {
			t.Fatalf("%s = %#v, %v", eventType, events, err)
		}
		return events[0].UserIDs
	}
	if users := seen("member.requested"); !slices.Equal(users, []string{owner.ID}) {
		t.Fatalf("member.requested reached %v, want only the owner", users)
	}
	if count(t, database, `SELECT count(*) FROM space_events WHERE event_type='member.requested' AND payload->>'name'=$1`, joiner.Username) != 1 {
		t.Fatal("the request event doesn't say who asked")
	}
	if err := database.DecideSpaceJoin(ctx, owner.ID, space.ID, joiner.ID, false); err != nil {
		t.Fatal(err)
	}
	if users := seen("member.request_decided"); !slices.Equal(users, []string{owner.ID}) {
		t.Fatalf("member.request_decided reached %v, want only the owner", users)
	}
}
