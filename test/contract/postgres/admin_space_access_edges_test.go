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
	if got := count(t, f.database, `SELECT count(*) FROM space_message_pins WHERE message_id=$1`, message.ID); got != 0 {
		t.Fatalf("pins = %d, want none", got)
	}
}

func TestAdminAccountsOnTheirWayOutNeitherBoostNorGetInvited(t *testing.T) {
	f := newRolesFixture(t, "admin-leaving-account")
	friend, err := f.database.CreateUserWithUsername("admin_leaving_friend", "admin-leaving-friend@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	makeFriends(t, f.database, f.ctx, f.owner, friend)
	exec(t, f.database, `UPDATE users SET lifecycle_state='pending_deletion',deletion_requested_at=NOW() WHERE id=$1`, friend.ID)
	if _, err := f.database.InviteFriendToSpaceWithToken(f.ctx, f.owner.ID, f.space.ID, friend.ID, "token-leaving"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("inviting a friend whose account is closing = %v, want ErrSpaceInvalid", err)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_invitations WHERE space_id=$1 AND by_account`, f.space.ID); got != 0 {
		t.Fatalf("invitations by account = %d, want none", got)
	}
	exec(t, f.database, `UPDATE users SET lifecycle_state='pending_deletion',deletion_requested_at=NOW() WHERE id=$1`, f.crew.ID)
	if err := f.database.SetSpaceBoosts(f.ctx, f.space.ID, f.crew.ID, 3); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("a closing account boosting = %v, want ErrAccountNotFound", err)
	}
	if got := count(t, f.database, `SELECT count(*) FROM space_boosts WHERE space_id=$1`, f.space.ID); got != 0 {
		t.Fatalf("boosts = %d, want none", got)
	}
}

func TestAdminAStrangerSeesNoSpacesIntegrations(t *testing.T) {
	f := newRolesFixture(t, "admin-integration-stranger")
	_, hash := newIntegrationToken(t)
	if _, err := f.database.CreateSpaceIntegration(f.ctx, f.owner.ID, f.space.ID,
		SpaceIntegrationInput{Name: "Board bot", Access: []string{"rooms.read"}}, hash); err != nil {
		t.Fatal(err)
	}
	stranger, err := f.database.CreateUser("admin-integration-stranger-out@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if listed, err := f.database.SpaceMemberIntegrations(f.ctx, stranger.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) || len(listed) != 0 {
		t.Fatalf("a stranger's view = %#v, %v, want ErrSpaceForbidden", listed, err)
	}
	listed, err := f.database.SpaceMemberIntegrations(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || len(listed) != 1 || listed[0].Name != "Board bot" {
		t.Fatalf("a member's view = %#v, %v", listed, err)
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
