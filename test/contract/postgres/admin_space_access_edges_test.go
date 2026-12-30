package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAdminANonReaderCannotDeleteOrPinAPrivateChannelsMessages(t *testing.T) {
	f := newRolesFixture(t, "admin-private-message")
	channel := f.privateChannel(t)
	message, _, err := f.database.TestingCreateSpaceConversationMessageWithReferences(f.ctx, f.crew.ID, f.space.ID, channel.ID,
		[]MessageSpan{{Type: "text", Text: "Crew only"}}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.DeleteSpaceConversationMessage(f.ctx, f.rest.ID, f.space.ID, channel.ID, message.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a non-reader deleting the message = %v, want ErrSpaceNotFound", err)
	}
	if err := f.database.SetSpaceMessagePinned(f.ctx, f.rest.ID, f.space.ID, channel.ID, message.ID, true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a non-reader pinning the message = %v, want ErrSpaceNotFound", err)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_messages WHERE id=$1`, message.ID); got != 1 {
		t.Fatalf("messages left = %d, want the crew's", got)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_messages WHERE id=$1 AND pinned_at IS NOT NULL`, message.ID); got != 0 {
		t.Fatalf("pins = %d, want none", got)
	}
}

func TestAdminAccountsOnTheirWayOutCannotBeInvited(t *testing.T) {
	f := newRolesFixture(t, "admin-leaving-account")
	friend, err := f.database.CreateUserWithUsername("admin_leaving_friend", "admin-leaving-friend@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, f.database, `UPDATE users SET lifecycle_state='pending_deletion',deletion_requested_at=NOW() WHERE id=$1`, friend.ID)
	if _, err := f.database.InviteUsernameToSpaceWithToken(f.ctx, f.owner.ID, f.space.ID, friend.Username, "token-leaving"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("inviting someone whose account is closing = %v, want ErrUserNotFound", err)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_invitations WHERE space_id=$1 AND by_account`, f.space.ID); got != 0 {
		t.Fatalf("invitations by account = %d, want none", got)
	}
}

func TestAdminASpaceWithoutItsEveryoneRoleStillGivesMembersTheDefaults(t *testing.T) {
	f := newRolesFixture(t, "admin-no-everyone")
	crew := f.role(t, "Crew")
	exec(t, f.database, `DELETE FROM space_roles WHERE space_id=$1 AND is_default`, f.space.ID)
	name := "Crew renamed"
	if renamed, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, crew.ID, SpaceRoleInput{Name: &name}); err != nil || renamed.Name != name {
		t.Fatalf("renaming a role without the everyone role = %#v, %v", renamed, err)
	}
	if _, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.rest.ID, f.space.ID, []MessageSpan{{Type: "text", Text: "Still here"}}, nil); err != nil {
		t.Fatalf("a member writing without the everyone role = %v", err)
	}
}
