package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestBlockedPeopleCarryTheirBannerVersion(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	ana, err := database.CreateUserWithUsername("profile_ana", "profile-ana@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	ben, err := database.CreateUserWithUsername("profile_ben", "profile-ben@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	version, err := database.BumpUserBannerVersion(ben.ID, "banners/"+ben.ID+"-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Block(ctx, ana.ID, ben.ID); err != nil {
		t.Fatal(err)
	}
	blocked, err := database.Blocked(ctx, ana.ID)
	if err != nil || len(blocked) != 1 || blocked[0].UserID != ben.ID || blocked[0].BannerVersion != version {
		t.Fatalf("Blocked() = %#v, %v; want ben with banner_version %d", blocked, err, version)
	}
	if theirs, err := database.Blocked(ctx, ben.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("Blocked(ben) = %#v, %v; want nobody", theirs, err)
	}
	if err := database.Unblock(ctx, ana.ID, ben.ID); err != nil {
		t.Fatal(err)
	}
	if blocked, err := database.Blocked(ctx, ana.ID); err != nil || len(blocked) != 0 {
		t.Fatalf("Blocked() after unblocking = %#v, %v; want nobody", blocked, err)
	}
}

func TestAnyoneSeesAPersonsPicture(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	ana, err := database.CreateUserWithUsername("picture_ana", "picture-ana@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	version, err := database.BumpUserAvatarVersion(ana.ID, "avatars/"+ana.ID+"-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	avatar, err := database.PersonAvatarReference(ctx, ana.ID)
	if err != nil {
		t.Fatalf("a stranger's picture error = %v", err)
	}
	if avatar.Version != version || avatar.ObjectKey != "avatars/"+ana.ID+"-0123456789abcdef" {
		t.Fatalf("PersonAvatarReference() = %#v, want version %d", avatar, version)
	}
	if _, err := database.PersonAvatarReference(ctx, "nobody"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("missing account's picture error = %v, want ErrSpaceNotFound", err)
	}
}
