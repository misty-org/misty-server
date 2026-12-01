package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func directPeople(t *testing.T, database *Database, prefix string, n int) []*User {
	t.Helper()
	people := make([]*User, n)
	for index := range people {
		name := fmt.Sprintf("%s_%d", prefix, index)
		user, err := database.CreateUserWithUsername(name, name+"@example.com", "password123")
		if err != nil {
			t.Fatal(err)
		}
		people[index] = user
	}
	return people
}

func memberIDs(conversation *DirectConversation) []string {
	ids := []string{}
	for _, member := range conversation.Members {
		ids = append(ids, member.UserID)
	}
	return ids
}

func hasDirect(t *testing.T, database *Database, ctx context.Context, userID, spaceID string) bool {
	t.Helper()
	listed, err := database.Directs(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listed {
		if item.ID == spaceID {
			return true
		}
	}
	return false
}

func TestGroupDirectsNeedFriendsAndHoldAtMostTenPeople(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "group_cap", 12)
	host, stranger := people[0], people[11]
	for _, friend := range people[1:11] {
		makeFriends(t, database, ctx, host, friend)
	}
	if _, err := database.CreateGroupDirect(ctx, host.ID, []string{people[1].ID, host.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("group of two error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.CreateGroupDirect(ctx, host.ID, []string{people[1].ID, stranger.ID}); !errors.Is(err, ErrNotFriends) {
		t.Fatalf("group with a stranger error = %v, want ErrNotFriends", err)
	}
	eleven := []string{}
	for _, person := range people[1:11] {
		eleven = append(eleven, person.ID)
	}
	if _, err := database.CreateGroupDirect(ctx, host.ID, append(eleven, stranger.ID)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("group of twelve error = %v, want ErrSpaceInvalid", err)
	}
	group, err := database.CreateGroupDirect(ctx, host.ID, eleven[:8])
	if err != nil {
		t.Fatal(err)
	}
	if group.Kind != "group" || group.Name != "" || len(group.Members) != 9 || !slices.Contains(memberIDs(group), host.ID) {
		t.Fatalf("group = %#v, want an unnamed group of nine with its host", group)
	}
	same, err := database.AddDirectMembers(ctx, host.ID, group.ID, []string{people[1].ID})
	if err != nil || len(same.Members) != 9 {
		t.Fatalf("adding an existing member = %#v, %v; want no change", same, err)
	}
	if _, err := database.AddDirectMembers(ctx, host.ID, group.ID, eleven[8:]); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("growing past ten error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.AddDirectMembers(ctx, people[1].ID, group.ID, []string{people[9].ID}); !errors.Is(err, ErrNotFriends) {
		t.Fatalf("a member adding someone they aren't friends with error = %v, want ErrNotFriends", err)
	}
	grown, err := database.AddDirectMembers(ctx, host.ID, group.ID, []string{people[9].ID})
	if err != nil || grown.ID != group.ID || len(grown.Members) != 10 {
		t.Fatalf("AddDirectMembers = %#v, %v; want the same group of ten", grown, err)
	}
	if _, err := database.AddDirectMembers(ctx, stranger.ID, group.ID, []string{stranger.ID}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("an outsider adding to the group error = %v, want ErrSpaceNotFound", err)
	}
	if _, err := database.AddDirectMembers(ctx, host.ID, group.ID, nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("adding nobody error = %v, want ErrSpaceInvalid", err)
	}
	if !hasDirect(t, database, ctx, people[9].ID, group.ID) || hasDirect(t, database, ctx, stranger.ID, group.ID) {
		t.Fatal("Directs should list the group for its members only")
	}
}

func TestAddingSomeoneToAPairDirectStartsANewGroup(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "pair_grow", 3)
	ana, ben, cal := people[0], people[1], people[2]
	makeFriends(t, database, ctx, ana, ben)
	makeFriends(t, database, ctx, ana, cal)
	pair, err := database.OpenDirect(ctx, ana.ID, ben.ID)
	if err != nil {
		t.Fatal(err)
	}
	group, err := database.AddDirectMembers(ctx, ana.ID, pair.ID, []string{cal.ID})
	if err != nil {
		t.Fatal(err)
	}
	if group.ID == pair.ID || group.Kind != "group" || len(group.Members) != 3 {
		t.Fatalf("AddDirectMembers(pair) = %#v, want a new group of three", group)
	}
	still, err := database.Direct(ctx, ben.ID, pair.ID)
	if err != nil || still.Kind != "direct" || len(still.Members) != 2 {
		t.Fatalf("the pair DM = %#v, %v; want it kept as it was", still, err)
	}
	if _, err := database.RenameGroupDirect(ctx, ana.ID, pair.ID, "Pair"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("renaming a pair DM error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.LeaveDirect(ctx, ana.ID, pair.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("leaving a pair DM error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.DeleteDirect(ctx, ana.ID, group.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("deleting a group DM error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.DeleteDirect(ctx, cal.ID, pair.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("an outsider deleting the pair error = %v, want ErrSpaceNotFound", err)
	}
	if err := database.DeleteDirect(ctx, ben.ID, pair.ID); err != nil {
		t.Fatal(err)
	}
	for _, user := range []*User{ana, ben} {
		if hasDirect(t, database, ctx, user.ID, pair.ID) {
			t.Fatalf("%s still lists the deleted pair DM", user.Username)
		}
	}
	reopened, err := database.OpenDirect(ctx, ben.ID, ana.ID)
	if err != nil || reopened.ID == pair.ID {
		t.Fatalf("OpenDirect after delete = %#v, %v; want a fresh DM", reopened, err)
	}
}

func TestGroupDirectRenameAndLeavingHandsItOn(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "group_leave", 4)
	host, second, third, stranger := people[0], people[1], people[2], people[3]
	makeFriends(t, database, ctx, host, second)
	makeFriends(t, database, ctx, host, third)
	group, err := database.CreateGroupDirect(ctx, host.ID, []string{second.ID, third.ID})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := database.RenameGroupDirect(ctx, second.ID, group.ID, "  Weekend  ")
	if err != nil || renamed.Name != "Weekend" {
		t.Fatalf("RenameGroupDirect = %#v, %v; want Weekend", renamed, err)
	}
	if _, err := database.RenameGroupDirect(ctx, stranger.ID, group.ID, "Mine"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("an outsider renaming error = %v, want ErrSpaceNotFound", err)
	}
	cleared, err := database.RenameGroupDirect(ctx, host.ID, group.ID, " ")
	if err != nil || cleared.Name != "" {
		t.Fatalf("clearing the name = %#v, %v; want no name", cleared, err)
	}
	ids, err := database.DirectMemberIDs(ctx, third.ID, group.ID)
	if err != nil || len(ids) != 3 {
		t.Fatalf("DirectMemberIDs = %v, %v; want three", ids, err)
	}
	if _, err := database.DirectMemberIDs(ctx, stranger.ID, group.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("DirectMemberIDs(outsider) error = %v, want ErrSpaceNotFound", err)
	}
	if err := database.LeaveDirect(ctx, host.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	heir := min(second.ID, third.ID)
	if owner := text(t, database, `SELECT owner_user_id FROM spaces WHERE id=$1`, group.ID); owner != heir {
		t.Fatalf("owner after the host left = %s, want %s", owner, heir)
	}
	if hasDirect(t, database, ctx, host.ID, group.ID) {
		t.Fatal("the host still lists the group after leaving")
	}
	left, err := database.Direct(ctx, third.ID, group.ID)
	if err != nil || len(left.Members) != 2 {
		t.Fatalf("group after one left = %#v, %v; want two members", left, err)
	}
	if err := database.LeaveDirect(ctx, second.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.LeaveDirect(ctx, third.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Direct(ctx, third.ID, group.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("group after everyone left error = %v, want ErrSpaceNotFound", err)
	}
	if state := text(t, database, `SELECT lifecycle_state FROM spaces WHERE id=$1`, group.ID); state != "pending_deletion" {
		t.Fatalf("emptied group lifecycle = %s, want pending_deletion", state)
	}
}

func TestDirectCallsFollowTheFriendship(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "dm_call", 3)
	ana, ben, cal := people[0], people[1], people[2]
	makeFriends(t, database, ctx, ana, ben)
	pair, err := database.OpenDirect(ctx, ana.ID, ben.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		user, room string
		want       bool
	}{
		{ana.ID, "dm:" + pair.ID, true},
		{cal.ID, "dm:" + pair.ID, false},
		{ana.ID, "lobby", false},
		{ana.ID, "space:" + pair.ID + ":voice:", false},
		{ana.ID, "space:" + pair.ID + ":voice:missing", false},
	} {
		if allowed, err := database.CanJoinCall(ctx, check.user, check.room); err != nil || allowed != check.want {
			t.Fatalf("CanJoinCall(%s) = %v, %v; want %v", check.room, allowed, err, check.want)
		}
	}
	exec(t, database, `DELETE FROM friendships`)
	if allowed, err := database.CanJoinCall(ctx, ana.ID, "dm:"+pair.ID); err != nil || allowed {
		t.Fatalf("CanJoinCall after the friendship ended = %v, %v; want false", allowed, err)
	}
	listed, err := database.Direct(ctx, ben.ID, pair.ID)
	if err != nil || !listed.ReadOnly {
		t.Fatalf("Direct after the friendship ended = %#v, %v; want read only", listed, err)
	}
}
