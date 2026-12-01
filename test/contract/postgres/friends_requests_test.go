package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func friendNames(people []Person) []string {
	names := []string{}
	for _, person := range people {
		names = append(names, person.Username)
	}
	return names
}

func requireFriendLists(t *testing.T, database *Database, ctx context.Context, user *User, friends, incoming, outgoing, blocked int) *FriendsList {
	t.Helper()
	list, err := database.Friends(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Friends) != friends || len(list.Incoming) != incoming || len(list.Outgoing) != outgoing || len(list.Blocked) != blocked {
		t.Fatalf("%s's lists = friends %v incoming %v outgoing %v blocked %v; want %d %d %d %d", user.Username,
			friendNames(list.Friends), friendNames(list.Incoming), friendNames(list.Outgoing), friendNames(list.Blocked),
			friends, incoming, outgoing, blocked)
	}
	return list
}

func TestCrossedFriendRequestsBecomeAFriendship(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "crossed", 2)
	ana, ben := people[0], people[1]
	if err := database.SendFriendRequest(ctx, ana.ID, "  "+ben.Username+"  "); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, ana, 0, 0, 1, 0)
	requireFriendLists(t, database, ctx, ben, 0, 1, 0, 0)
	if err := database.SendFriendRequest(ctx, ana.ID, ben.Username); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, ben, 0, 1, 0, 0)
	if err := database.AcceptFriendRequest(ctx, ana.ID, ben.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("accepting one's own request error = %v, want ErrSpaceNotFound", err)
	}
	if err := database.SendFriendRequest(ctx, ben.ID, ana.Username); err != nil {
		t.Fatal(err)
	}
	list := requireFriendLists(t, database, ctx, ana, 1, 0, 0, 0)
	if list.Friends[0].UserID != ben.ID {
		t.Fatalf("friends = %v, want ben", friendNames(list.Friends))
	}
	if err := database.SendFriendRequest(ctx, ana.ID, ana.Username); err != nil {
		t.Fatal(err)
	}
	if err := database.SendFriendRequest(ctx, ana.ID, ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("blank username error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.Unfriend(ctx, ana.ID, ben.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.Unfriend(ctx, ana.ID, ben.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("unfriending twice error = %v, want ErrSpaceNotFound", err)
	}
	requireFriendLists(t, database, ctx, ben, 0, 0, 0, 0)
}

func TestFriendRequestsCanBeWithdrawnOrClearedByTheirReceiver(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "withdraw", 4)
	me, ana, ben, cal := people[0], people[1], people[2], people[3]
	for _, sender := range []*User{ana, ben} {
		if err := database.SendFriendRequest(ctx, sender.ID, me.Username); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SendFriendRequest(ctx, me.ID, cal.Username); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, me, 0, 2, 1, 0)
	if err := database.RemoveFriendRequest(ctx, me.ID, cal.ID); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, cal, 0, 0, 0, 0)
	if err := database.ClearIncomingFriendRequests(ctx, me.ID); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, me, 0, 0, 0, 0)
	requireFriendLists(t, database, ctx, ana, 0, 0, 0, 0)
	makeFriends(t, database, ctx, me, ana)
	if err := database.RemoveFriendRequest(ctx, me.ID, ana.ID); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, me, 1, 0, 0, 0)
	if err := database.ClearIncomingFriendRequests(ctx, me.ID); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, me, 1, 0, 0, 0)
}

func TestBlockingEndsTheFriendshipAndItsDirectUntilUnblocked(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "blocking", 2)
	ana, ben := people[0], people[1]
	makeFriends(t, database, ctx, ana, ben)
	pair, err := database.OpenDirect(ctx, ana.ID, ben.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Block(ctx, ana.ID, ana.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("blocking oneself error = %v, want ErrSpaceInvalid", err)
	}
	if err := database.Block(ctx, ana.ID, "missing-user"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("blocking nobody error = %v, want ErrSpaceNotFound", err)
	}
	if err := database.Block(ctx, ben.ID, ana.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.Block(ctx, ben.ID, ana.ID); err != nil {
		t.Fatalf("blocking twice error = %v, want nil", err)
	}
	list := requireFriendLists(t, database, ctx, ben, 0, 0, 0, 1)
	if list.Blocked[0].UserID != ana.ID {
		t.Fatalf("blocked = %v, want ana", friendNames(list.Blocked))
	}
	requireFriendLists(t, database, ctx, ana, 0, 0, 0, 0)
	if hasDirect(t, database, ctx, ana.ID, pair.ID) || hasDirect(t, database, ctx, ben.ID, pair.ID) {
		t.Fatal("the DM outlived the block")
	}
	if err := database.SendFriendRequest(ctx, ana.ID, ben.Username); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, ben, 0, 0, 0, 1)
	if _, err := database.OpenDirect(ctx, ana.ID, ben.ID); !errors.Is(err, ErrNotFriends) {
		t.Fatalf("OpenDirect while blocked error = %v, want ErrNotFriends", err)
	}
	if err := database.Unblock(ctx, ana.ID, ben.ID); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, ben, 0, 0, 0, 1)
	if err := database.Unblock(ctx, ben.ID, ana.ID); err != nil {
		t.Fatal(err)
	}
	makeFriends(t, database, ctx, ana, ben)
	requireFriendLists(t, database, ctx, ben, 1, 0, 0, 0)
}

func TestFriendRequestPrivacyDefaultsToEveryone(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := directPeople(t, database, "privacy", 3)
	quiet, coworker, stranger := people[0], people[1], people[2]
	if privacy, err := database.Privacy(ctx, quiet.ID); err != nil || privacy.FriendRequests != "everyone" {
		t.Fatalf("Privacy() = %#v, %v; want everyone", privacy, err)
	}
	if _, err := database.SetPrivacy(ctx, quiet.ID, FriendPrivacy{FriendRequests: "nobody"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("SetPrivacy(nobody) error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.SetPrivacy(ctx, quiet.ID, FriendPrivacy{FriendRequests: "shared_spaces"}); err != nil {
		t.Fatal(err)
	}
	if privacy, err := database.Privacy(ctx, quiet.ID); err != nil || privacy.FriendRequests != "shared_spaces" {
		t.Fatalf("Privacy() = %#v, %v; want shared_spaces", privacy, err)
	}
	space := createTestSpace(t, database, ctx, quiet.ID, "Office")
	join(t, database, ctx, quiet.ID, space.ID, coworker)
	for _, sender := range []*User{coworker, stranger} {
		if err := database.SendFriendRequest(ctx, sender.ID, quiet.Username); err != nil {
			t.Fatal(err)
		}
	}
	list := requireFriendLists(t, database, ctx, quiet, 0, 1, 0, 0)
	if list.Incoming[0].UserID != coworker.ID {
		t.Fatalf("incoming = %v, want only the coworker", friendNames(list.Incoming))
	}
	if _, err := database.SetPrivacy(ctx, quiet.ID, FriendPrivacy{FriendRequests: "everyone"}); err != nil {
		t.Fatal(err)
	}
	if err := database.SendFriendRequest(ctx, stranger.ID, quiet.Username); err != nil {
		t.Fatal(err)
	}
	requireFriendLists(t, database, ctx, quiet, 0, 2, 0, 0)
}
