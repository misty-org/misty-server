package db

import (
	"context"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func requireHidden(t *testing.T, database *Database, ctx context.Context, viewer, other *User, why string) {
	t.Helper()
	if _, err := database.PersonBannerReference(ctx, viewer.ID, other.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("%s: banner error = %v, want ErrSpaceNotFound", why, err)
	}
}

func TestPersonProfileIsPublicToSignedInPeople(t *testing.T) {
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
	if _, err := database.BumpUserBannerVersion(ben.ID, "banners/"+ben.ID+"-test"); err != nil {
		t.Fatal(err)
	}

	requireHidden(t, database, ctx, ana, ana, "asking about yourself")
	requireHidden(t, database, ctx, ana, &User{ID: "nobody"}, "an account that doesn't exist")

	banner, err := database.PersonBannerReference(ctx, ana.ID, ben.ID)
	if err != nil {
		t.Fatalf("a stranger's banner error = %v", err)
	}
	if banner.Version == 0 || banner.ObjectKey != "banners/"+ben.ID+"-test" {
		t.Fatalf("a stranger's banner = %#v, want the uploaded one", banner)
	}
	if err := database.Block(ctx, ana.ID, ben.ID); err != nil {
		t.Fatal(err)
	}
	blocked, err := database.Blocked(ctx, ana.ID)
	if err != nil || len(blocked) != 1 || blocked[0].UserID != ben.ID || blocked[0].BannerVersion != banner.Version {
		t.Fatalf("Blocked() = %#v, %v; want ben with banner_version %d", blocked, err, banner.Version)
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
