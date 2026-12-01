package db

import (
	"errors"
	"testing"

	"github.com/misty-org/misty-server/internal/avatars"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func TestSpacePicturesNeedRenameRightsAndVersionForward(t *testing.T) {
	f := newRolesFixture(t, "space-picture")
	outsider, err := f.database.CreateUserWithUsername("picture_outsider", "picture-outsider@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if SpaceAvatarObjectKey(f.space.ID) != "avatars/space-"+f.space.ID {
		t.Fatalf("SpaceAvatarObjectKey = %s", SpaceAvatarObjectKey(f.space.ID))
	}
	if err := f.database.RequireSpacePictureAuthority(f.ctx, f.crew.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member's picture rights error = %v, want ErrSpaceForbidden", err)
	}
	if _, err := f.database.SetSpaceAvatar(f.ctx, f.crew.ID, f.space.ID, true); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member setting the picture error = %v, want ErrSpaceForbidden", err)
	}
	if err := f.database.RequireSpacePictureAuthority(f.ctx, f.owner.ID, "space_missing"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a missing Space error = %v, want ErrSpaceNotFound", err)
	}
	first, err := f.database.SetSpaceAvatar(f.ctx, f.owner.ID, f.space.ID, true)
	if err != nil || first <= 0 {
		t.Fatalf("SetSpaceAvatar = %d, %v", first, err)
	}
	second, err := f.database.SetSpaceAvatar(f.ctx, f.owner.ID, f.space.ID, true)
	if err != nil || second <= first {
		t.Fatalf("a second picture = %d, %v; want a newer version than %d", second, err, first)
	}
	if seen, err := f.database.SpaceAvatarVersion(f.ctx, f.rest.ID, f.space.ID); err != nil || seen != second {
		t.Fatalf("SpaceAvatarVersion(member) = %d, %v; want %d", seen, err, second)
	}
	if _, err := f.database.SpaceAvatarVersion(f.ctx, outsider.ID, f.space.ID); err == nil {
		t.Fatal("an outsider read the Space's picture version")
	}
	editors := f.role(t, "Editors", spaces.PermissionSpaceRename)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{editors.ID}); err != nil {
		t.Fatal(err)
	}
	decoration, err := f.database.SetSpaceAvatarDecoration(f.ctx, f.crew.ID, f.space.ID, avatars.Decoration{Outline: "#aabbcc"})
	if err != nil || decoration.Outline != "#aabbcc" {
		t.Fatalf("SetSpaceAvatarDecoration = %#v, %v", decoration, err)
	}
	if _, err := f.database.SetSpaceAvatarDecoration(f.ctx, f.rest.ID, f.space.ID, avatars.Decoration{}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member changing the outline error = %v, want ErrSpaceForbidden", err)
	}
	removed, err := f.database.SetSpaceAvatar(f.ctx, f.crew.ID, f.space.ID, false)
	if err != nil || removed != 0 {
		t.Fatalf("removing the picture = %d, %v; want version 0", removed, err)
	}
	cursor := f.lastEventID(t, f.rest.ID)
	if err := f.database.AnnounceMemberAvatar(f.ctx, f.crew.ID, 7); err != nil {
		t.Fatal(err)
	}
	if err := f.database.AnnounceMemberAvatarDecoration(f.ctx, f.crew.ID, avatars.Decoration{Outline: "#112233"}); err != nil {
		t.Fatal(err)
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, cursor, 100)
	if err != nil {
		t.Fatal(err)
	}
	updates := 0
	for _, event := range events {
		if event.EventType == "member.updated" && event.EntityID == f.crew.ID {
			updates++
		}
	}
	if updates != 2 {
		t.Fatalf("member.updated events seen by a fellow member = %d, want 2", updates)
	}
}

func TestGroupDirectPicturesBelongToTheirMembers(t *testing.T) {
	f := newRolesFixture(t, "group-picture")
	database := f.database
	people := directPeople(t, database, "group_pic", 3)
	host, friend, other := people[0], people[1], people[2]
	makeFriends(t, database, f.ctx, host, friend)
	makeFriends(t, database, f.ctx, host, other)
	group, err := database.CreateGroupDirect(f.ctx, host.ID, []string{friend.ID, other.ID})
	if err != nil {
		t.Fatal(err)
	}
	if version, err := database.SetSpaceAvatar(f.ctx, friend.ID, group.ID, true); err != nil || version <= 0 {
		t.Fatalf("a group member setting its picture = %d, %v", version, err)
	}
	if listed, err := database.Direct(f.ctx, other.ID, group.ID); err != nil || listed.AvatarVersion <= 0 {
		t.Fatalf("Direct after the picture changed = %#v, %v", listed, err)
	}
	if _, err := database.SetSpaceAvatar(f.ctx, f.owner.ID, group.ID, true); err == nil {
		t.Fatal("an outsider set a group DM's picture")
	}
	pair, err := database.OpenDirect(f.ctx, host.ID, friend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RequireSpacePictureAuthority(f.ctx, host.ID, pair.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a pair DM's picture rights error = %v, want ErrSpaceInvalid", err)
	}
}
