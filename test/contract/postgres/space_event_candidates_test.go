package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) recordEvent(t *testing.T, actorID, eventType, entityID, payload string) int64 {
	t.Helper()
	var id int64
	if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `INSERT INTO space_events(space_id,actor_user_id,event_type,entity_id,payload)
			VALUES($1,NULLIF($2,''),$3,$4,$5::jsonb) RETURNING id`, f.space.ID, actorID, eventType, entityID, payload).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func sortedUsers(ids ...string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

func sameUserSet(got, want []string) bool {
	got, want = sortedUsers(got...), sortedUsers(want...)
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestEventCandidatesAreTheSpacesMembersOrOnlyTheActor(t *testing.T) {
	f := newRolesFixture(t, "candidates")
	everyone := []string{f.owner.ID, f.crew.ID, f.rest.ID}
	updated := f.recordEvent(t, f.owner.ID, "space.updated", f.space.ID, `{}`)
	if got, err := f.database.SpaceEventCandidateUsers(f.ctx, updated); err != nil || !sameUserSet(got, everyone) {
		t.Fatalf("candidates for a Space-wide event = %v, %v", got, err)
	}
	for _, private := range []string{"read.conversation", "library.upload_finished"} {
		id := f.recordEvent(t, f.crew.ID, private, "x", `{}`)
		if got, err := f.database.SpaceEventCandidateUsers(f.ctx, id); err != nil || !sameUserSet(got, []string{f.crew.ID}) {
			t.Fatalf("candidates for %s = %v, %v, want only its actor", private, got, err)
		}
	}
	if got, err := f.database.SpaceEventCandidateUsers(f.ctx, 1<<62); err != nil || len(got) != 0 {
		t.Fatalf("candidates for a missing event = %v, %v", got, err)
	}
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.database.SpaceEventCandidateUsers(f.ctx, updated); err != nil || !sameUserSet(got, []string{f.owner.ID, f.crew.ID}) {
		t.Fatalf("candidates after a member left = %v, %v", got, err)
	}
}

func TestEventsReachOnlyTheMembersAllowedToSeeThem(t *testing.T) {
	f := newAgentThreadFixture(t, "event-audience")
	stranger, err := f.database.CreateUser("event-audience-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	asked := []string{f.owner.ID, f.crew.ID, f.rest.ID, stranger.ID}
	visibleTo := func(eventID int64) []string {
		t.Helper()
		event, visible, err := f.database.SpaceEventForUsers(f.ctx, eventID, asked)
		if err != nil || event.ID != eventID || event.SpaceID != f.space.ID {
			t.Fatalf("SpaceEventForUsers(%d) = %#v, %v", eventID, event, err)
		}
		return visible
	}
	members := []string{f.owner.ID, f.crew.ID, f.rest.ID}
	if got := visibleTo(f.recordEvent(t, f.owner.ID, "role.updated", "r", `{}`)); !sameUserSet(got, members) {
		t.Fatalf("a Space-wide event reached %v", got)
	}
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "read.conversation", "c", `{}`)); !sameUserSet(got, []string{f.crew.ID}) {
		t.Fatalf("a read marker reached %v", got)
	}
	if got := visibleTo(f.recordEvent(t, f.owner.ID, "conversation.removed", "c", `{"user_id":"`+f.rest.ID+`"}`)); !sameUserSet(got, []string{f.rest.ID}) {
		t.Fatalf("a removal notice reached %v", got)
	}
	deleted := `{"participant_user_ids":["` + f.crew.ID + `"]}`
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "conversation.deleted", "c", deleted)); !sameUserSet(got, []string{f.crew.ID}) {
		t.Fatalf("a deleted conversation reached %v", got)
	}
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "mystery.happened", "m", `{}`)); len(got) != 0 {
		t.Fatalf("an unknown event reached %v", got)
	}
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "agent_thread.updated", "t", `{}`)); !sameUserSet(got, members) {
		t.Fatalf("a thread update reached %v", got)
	}
	private := `{"owner_user_id":"` + f.crew.ID + `","visibility":"private"}`
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "agent.updated", threadAgentID, private)); !sameUserSet(got, []string{f.crew.ID}) {
		t.Fatalf("a private agent's change reached %v", got)
	}

	channel := f.privateChannel(t)
	message := `{"conversation_id":"` + channel.ID + `"}`
	if got := visibleTo(f.recordEvent(t, f.crew.ID, "message.created", "m", message)); !includesUser(got, f.crew.ID) || includesUser(got, f.rest.ID) {
		t.Fatalf("a private channel's message reached %v", got)
	}

	if _, _, err := f.database.SpaceEventForUsers(f.ctx, 1<<62, asked); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a missing event = %v", err)
	}
}

func includesUser(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}
