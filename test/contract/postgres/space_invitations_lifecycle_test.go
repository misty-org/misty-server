package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func pendingInviteIDs(t *testing.T, database *Database, ctx context.Context, actorID, spaceID string) []string {
	t.Helper()
	pending, err := database.PendingSpaceInvitations(ctx, actorID, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, invite := range pending {
		ids = append(ids, invite.ID)
	}
	return ids
}

func TestInvitationLinksPreviewRefreshAndRevoke(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "invite_link", 2)
	owner, outsider := people[0], people[1]
	space := createTestSpace(t, database, ctx, owner.ID, "Garden club")
	if _, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, "", "token-blank"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("invite with no email error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, "new@example.com", " "); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("invite with no token error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.InviteToSpaceWithToken(ctx, outsider.ID, space.ID, "new@example.com", "token-outsider"); err == nil {
		t.Fatal("an outsider invited people into the Space")
	}
	first, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, "New@Example.com", "token-first")
	if err != nil {
		t.Fatal(err)
	}
	if first.InvitedUserID != nil || first.InvitedEmail != "new@example.com" || first.SpaceName != "Garden club" || first.InviterName != owner.Username {
		t.Fatalf("invite = %#v, want an email invite for someone without an account", first)
	}
	preview, err := database.SpaceInvitationPreview(ctx, "token-first")
	if err != nil || preview.SpaceName != "Garden club" || preview.InviterName != owner.Username || preview.InvitedEmail != "new@example.com" {
		t.Fatalf("SpaceInvitationPreview = %#v, %v", preview, err)
	}
	second, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, "new@example.com", "token-second")
	if err != nil {
		t.Fatal(err)
	}
	if ids := pendingInviteIDs(t, database, ctx, owner.ID, space.ID); len(ids) != 1 || ids[0] != second.ID {
		t.Fatalf("pending = %v, want only the newest invite %s", ids, second.ID)
	}
	if _, err := database.SpaceInvitationPreview(ctx, "token-first"); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("superseded link preview error = %v, want ErrSpaceInviteNotFound", err)
	}
	refreshed, err := database.RefreshSpaceInvitation(ctx, owner.ID, space.ID, second.ID, "token-third")
	if err != nil || refreshed.ID != second.ID || refreshed.InvitedEmail != "new@example.com" || !refreshed.ExpiresAt.After(second.CreatedAt) {
		t.Fatalf("RefreshSpaceInvitation = %#v, %v", refreshed, err)
	}
	if _, err := database.SpaceInvitationPreview(ctx, "token-second"); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("old link after refresh error = %v, want ErrSpaceInviteNotFound", err)
	}
	if _, err := database.PendingSpaceInvitations(ctx, outsider.ID, space.ID); err == nil {
		t.Fatal("an outsider listed the Space's invitations")
	}
	if err := database.RevokeSpaceInvitation(ctx, outsider.ID, space.ID, second.ID); err == nil {
		t.Fatal("an outsider revoked an invitation")
	}
	if err := database.RevokeSpaceInvitation(ctx, owner.ID, space.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.RevokeSpaceInvitation(ctx, owner.ID, space.ID, second.ID); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("revoking twice error = %v, want ErrSpaceInviteNotFound", err)
	}
	if _, err := database.RefreshSpaceInvitation(ctx, owner.ID, space.ID, second.ID, "token-fourth"); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("refreshing a revoked invite error = %v, want ErrSpaceInviteNotFound", err)
	}
	if _, err := database.RespondToSpaceInviteToken(ctx, outsider.ID, "token-third", true); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("accepting a revoked link error = %v, want ErrSpaceInviteNotFound", err)
	}
	if ids := pendingInviteIDs(t, database, ctx, owner.ID, space.ID); len(ids) != 0 {
		t.Fatalf("pending after revoke = %v, want none", ids)
	}
}

func TestInvitationsAnswerOnlyTheirInviteeOnce(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "invite_answer", 3)
	owner, guest, other := people[0], people[1], people[2]
	space := createTestSpace(t, database, ctx, owner.ID, "Book club")
	invite, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, guest.Email, "token-guest")
	if err != nil {
		t.Fatal(err)
	}
	if invite.InvitedUserID == nil || *invite.InvitedUserID != guest.ID {
		t.Fatalf("invite = %#v, want it tied to the guest's account", invite)
	}
	incoming, err := database.IncomingSpaceInvites(ctx, guest.ID)
	if err != nil || len(incoming) != 1 || incoming[0].ID != invite.ID || incoming[0].InviterName != owner.Username {
		t.Fatalf("IncomingSpaceInvites(guest) = %#v, %v", incoming, err)
	}
	if theirs, err := database.IncomingSpaceInvites(ctx, other.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("IncomingSpaceInvites(other) = %#v, %v; want none", theirs, err)
	}
	if _, err := database.RespondToSpaceInviteToken(ctx, other.ID, "token-guest", true); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("someone else accepting error = %v, want ErrSpaceInviteNotFound", err)
	}
	joined, err := database.RespondToSpaceInviteToken(ctx, guest.ID, "token-guest", true)
	if err != nil || joined.ID != space.ID || joined.Role != "member" {
		t.Fatalf("RespondToSpaceInviteToken = %#v, %v", joined, err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, guest.ID, invite.ID, true); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("accepting twice error = %v, want ErrSpaceInviteNotFound", err)
	}
	if _, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, guest.Email, "token-again"); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("inviting a member error = %v, want ErrSpaceConflict", err)
	}
	declined, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, other.Email, "token-other")
	if err != nil {
		t.Fatal(err)
	}
	if space, err := database.RespondToSpaceInvite(ctx, other.ID, declined.ID, false); err != nil || space != nil {
		t.Fatalf("declining = %#v, %v; want nothing", space, err)
	}
	if theirs, err := database.IncomingSpaceInvites(ctx, other.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("invites after declining = %#v, %v; want none", theirs, err)
	}
	expiring, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, other.Email, "token-late")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, database, `UPDATE space_invitations SET expires_at=now()-interval '1 minute' WHERE id=$1`, expiring.ID)
	if _, err := database.RespondToSpaceInvite(ctx, other.ID, expiring.ID, true); !errors.Is(err, ErrSpaceInviteExpired) {
		t.Fatalf("accepting an expired invite error = %v, want ErrSpaceInviteExpired", err)
	}
	if n := count(t, database, `SELECT count(*) FROM space_members WHERE space_id=$1 AND user_id=$2`, space.ID, other.ID); n != 0 {
		t.Fatal("an expired invitation let someone in")
	}
}

func TestUsernameInvitationsKeepTheEmailPrivate(t *testing.T) {
	database := openTestDatabase(t)
	ctx := context.Background()
	people := newPeople(t, database, "invite_friend", 4)
	owner, friend, stranger, blocker := people[0], people[1], people[2], people[3]
	space := createTestSpace(t, database, ctx, owner.ID, "Band")
	if _, err := database.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, " ", "token-none"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("inviting no username error = %v, want ErrSpaceInvalid", err)
	}
	if _, err := database.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, "nobody_here", "token-nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("inviting an unknown username error = %v, want ErrUserNotFound", err)
	}
	if err := database.Block(ctx, blocker.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, blocker.Username, "token-blocked"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("inviting someone who blocked the inviter error = %v, want ErrSpaceForbidden", err)
	}
	if _, err := database.InviteToSpaceWithToken(ctx, owner.ID, space.ID, blocker.Email, "token-blocked-email"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("inviting someone who blocked the inviter by email error = %v, want ErrSpaceForbidden", err)
	}
	if err := database.Block(ctx, owner.ID, stranger.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, stranger.Username, "token-stranger"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("inviting someone the inviter blocked error = %v, want ErrSpaceForbidden", err)
	}
	invite, err := database.InviteUsernameToSpaceWithToken(ctx, owner.ID, space.ID, " "+strings.ToUpper(friend.Username)+" ", "token-friend")
	if err != nil {
		t.Fatal(err)
	}
	if !invite.ByAccount || invite.InvitedEmail != "" || invite.InvitedUserID == nil || *invite.InvitedUserID != friend.ID {
		t.Fatalf("username invite = %#v, want by account with the email hidden", invite)
	}
	pending, err := database.PendingSpaceInvitations(ctx, owner.ID, space.ID)
	if err != nil || len(pending) != 1 || pending[0].InvitedEmail != "" || !pending[0].ByAccount {
		t.Fatalf("PendingSpaceInvitations = %#v, %v; want the invitee's email hidden", pending, err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, stranger.ID, invite.ID, true); err == nil {
		t.Fatal("someone else answered an invitation bound to another account")
	}
	if _, err := database.RespondToSpaceInvite(ctx, friend.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
	avatar, err := database.SpaceMemberAvatarReference(ctx, owner.ID, space.ID, friend.ID)
	if err != nil || avatar.ObjectKey != "avatars/"+friend.ID {
		t.Fatalf("SpaceMemberAvatarReference = %#v, %v", avatar, err)
	}
	if _, err := database.SpaceMemberAvatarReference(ctx, stranger.ID, space.ID, friend.ID); err == nil {
		t.Fatal("a stranger read a member's picture")
	}
	if _, err := database.SpaceMemberAvatarReference(ctx, friend.ID, space.ID, stranger.ID); err == nil {
		t.Fatal("a member read a non-member's picture through the Space")
	}
	people2, err := database.SpacePeople(ctx, owner.ID)
	if err != nil || len(people2) != 1 || people2[0].UserID != friend.ID || people2[0].Email != friend.Email {
		t.Fatalf("SpacePeople = %#v, %v; want the friend", people2, err)
	}
	if theirs, err := database.SpacePeople(ctx, stranger.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("SpacePeople(stranger) = %#v, %v; want nobody", theirs, err)
	}
}
