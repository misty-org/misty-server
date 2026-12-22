package db

import (
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) rejoin(t *testing.T, member *User) {
	t.Helper()
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, f.space.ID, member.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, member.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestLeavingLeavesTheOtherADirectChat(t *testing.T) {
	f := newRolesFixture(t, "private-leave")
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.crew.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "before I go"}}, nil, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.database.LeaveSpace(f.ctx, f.crew.ID, f.space.ID); err != nil {
		t.Fatal(err)
	}
	kept := listedChannel(t, f, f.rest.ID, direct.ID)
	if kept == nil || kept.LeftUserID == nil || *kept.LeftUserID != f.crew.ID || kept.LeftName == "" || kept.LeftAt == nil ||
		slices.Contains(kept.Permissions, "messages.write") || len(kept.Participants) != 1 {
		t.Fatalf("the other person's direct chat after the leave = %#v", kept)
	}
	if messages, err := f.database.SpaceConversationMessages(f.ctx, f.rest.ID, f.space.ID, direct.ID, 0, 50); err != nil || len(messages) != 1 {
		t.Fatalf("the history the other person keeps = %d messages, %v", len(messages), err)
	}
	if _, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.rest.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "hello?"}}, nil, nil, "", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("writing into a direct chat whose other side left: %v", err)
	}
	if _, err := f.database.SpaceConversationMessages(f.ctx, f.crew.ID, f.space.ID, direct.ID, 0, 50); err == nil {
		t.Fatal("the leaver still reads the direct chat")
	}
	updates := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.updated' AND entity_id=$1
		AND payload->>'viewer_user_id'=$2 AND payload->>'left_at' IS NOT NULL`, direct.ID, f.rest.ID)
	if updates != 1 {
		t.Fatalf("the other person heard of the leave %d times", updates)
	}

	f.rejoin(t, f.crew)
	fresh, created := f.direct(t, f.crew.ID, f.rest.ID)
	if !created || fresh.ID == direct.ID {
		t.Fatal("a direct chat after rejoining reopened the old history")
	}
	if listedChannel(t, f, f.crew.ID, direct.ID) != nil {
		t.Fatal("the leaver got the old direct chat back by rejoining")
	}
	if err := f.database.DeleteOrClearSpaceConversation(f.ctx, f.rest.ID, f.space.ID, direct.ID); err != nil {
		t.Fatalf("the one who stayed deleting the left direct chat: %v", err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if seen := listedChannel(t, f, f.crew.ID, fresh.ID); seen == nil || seen.LeftUserID == nil || *seen.LeftUserID != f.rest.ID {
		t.Fatalf("after a removal the other side sees %#v", seen)
	}
}

func TestRolesNeverReachDirectChats(t *testing.T) {
	f := newRolesFixture(t, "private-roles")
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	everyone := f.everyone(t)
	none := []string{"messages.read", "messages.write"}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &none}); err != nil {
		t.Fatal(err)
	}
	if removed := count(t, f.database, `SELECT count(*) FROM space_events WHERE event_type='conversation.removed' AND entity_id=$1`,
		direct.ID); removed != 0 {
		t.Fatalf("a role change announced %d removals from private channels", removed)
	}
	if listedChannel(t, f, f.owner.ID, direct.ID) != nil {
		t.Fatal("the Space's owner reaches a private channel through roles")
	}
	if listedChannel(t, f, f.crew.ID, direct.ID) == nil || listedChannel(t, f, f.rest.ID, direct.ID) == nil {
		t.Fatal("a role change took a private channel from its members")
	}
}
