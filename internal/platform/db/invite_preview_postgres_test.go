package db_test

import (
	"github.com/misty-org/misty-server/test/testkit"
	"testing"
)

func TestSpaceInvitePreviewCountsOnlySharedChannels(t *testing.T) {
	db := testkit.OpenDatabase(t)
	ctx := t.Context()
	owner, err := db.CreateUserWithUsername("inviter", "invite-owner@example.test", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space, err := db.TestingCreateSpace(ctx, owner.ID, "Invitation")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.InviteToSpaceWithToken(ctx, owner.ID, space.ID, "friend@example.test", "test-hash"); err != nil {
		t.Fatal(err)
	}
	before, err := db.SpaceInvitationPreview(ctx, "test-hash")
	if err != nil {
		t.Fatal(err)
	}
	if before.MemberCount != 1 {
		t.Fatalf("got %d members", before.MemberCount)
	}
	if _, err = db.CreateSpaceConversation(ctx, owner.ID, space.ID, "public", nil); err != nil {
		t.Fatal(err)
	}
	after, err := db.SpaceInvitationPreview(ctx, "test-hash")
	if err != nil {
		t.Fatal(err)
	}
	if after.ChannelCount != before.ChannelCount+1 {
		t.Fatalf("unexpected preview count %d after %d", after.ChannelCount, before.ChannelCount)
	}
}
