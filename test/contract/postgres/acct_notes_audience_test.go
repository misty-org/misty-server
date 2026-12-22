package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func acctEventTypesFor(t *testing.T, f rolesFixture, userID string, after int64, entityID string) []string {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, userID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, event := range events {
		if event.EntityID == entityID {
			out = append(out, event.EventType)
		}
	}
	return out
}

func acctRoomNote(t *testing.T, f rolesFixture) *SpaceNote {
	t.Helper()
	channel := f.privateChannel(t)
	audience := SpaceResourceAudience{Kind: SpaceAudienceConversation, ConversationID: channel.ID}
	note, err := f.database.TestingSeedNote(f.ctx, f.crew.ID, f.space.ID, "Crew notes", audience, "", "public")
	if err != nil {
		t.Fatalf("TestingSeedNote(crew) error = %v", err)
	}
	return note
}

func TestAcctNoteInAPrivateChannelOpensOnlyToItsReaders(t *testing.T) {
	f := newRolesFixture(t, "acct-note-room")
	note := acctRoomNote(t, f)

	crew, err := f.database.NoteAccessFor(f.ctx, f.crew.ID, note.ID)
	if err != nil || !crew.CanView || !crew.CanEdit || !crew.CanDelete || crew.Role != NoteRoleCreator {
		t.Fatalf("NoteAccessFor(crew) = %#v, %v; want the creator's full access", crew, err)
	}
	rest, err := f.database.NoteAccessFor(f.ctx, f.rest.ID, note.ID)
	if err != nil || rest != (NoteAccess{}) {
		t.Fatalf("NoteAccessFor(rest) = %#v, %v; want no access", rest, err)
	}
	if access, err := f.database.SpaceNoteByID(f.ctx, f.crew.ID, note.ID); err != nil || access == nil {
		t.Fatalf("SpaceNoteByID(crew) = %#v, %v", access, err)
	}
	if _, err := f.database.SpaceNoteByID(f.ctx, f.rest.ID, note.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("SpaceNoteByID(rest) error = %v, want ErrSpaceNotFound", err)
	}
	stored, err := f.database.SpaceNoteByID(f.ctx, f.crew.ID, note.ID)
	if err != nil || stored.TitleProjection != "Crew notes" || stored.LifecycleState != NoteLifecycleActive {
		t.Fatalf("the note after a non-reader's attempts = %#v, %v", stored, err)
	}
}

func TestAcctVisibilityChangesOfAChannelNoteReachOnlyItsReaders(t *testing.T) {
	f := newRolesFixture(t, "acct-note-visibility")
	note := acctRoomNote(t, f)
	restCursor, crewCursor := f.lastEventID(t, f.rest.ID), f.lastEventID(t, f.crew.ID)

	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "note", note.ID, VisibilityPrivate); err != nil {
		t.Fatalf("SetSpaceItemVisibility() error = %v", err)
	}
	if got := acctEventTypesFor(t, f, f.crew.ID, crewCursor, note.ID); !contains(got, "item.visibility_changed") {
		t.Fatalf("the creator's events = %v, want item.visibility_changed", got)
	}
	if got := acctEventTypesFor(t, f, f.rest.ID, restCursor, note.ID); len(got) != 0 {
		t.Fatalf("a member who cannot read the channel got %v", got)
	}
}

func TestAcctVisibilityChangesOfASpaceNoteReachEveryMember(t *testing.T) {
	f := newRolesFixture(t, "acct-note-public")
	note, err := f.database.TestingSeedSpaceNote(f.ctx, f.crew.ID, f.space.ID, "Open plans")
	if err != nil {
		t.Fatal(err)
	}
	cursor := f.lastEventID(t, f.rest.ID)
	if err := f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "note", note.ID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if got := acctEventTypesFor(t, f, f.rest.ID, cursor, note.ID); !contains(got, "item.visibility_changed") {
		t.Fatalf("a member who had the note got %v, want item.visibility_changed to drop it", got)
	}
	if access, err := f.database.NoteAccessFor(f.ctx, f.rest.ID, note.ID); err != nil || access.CanView {
		t.Fatalf("NoteAccessFor(rest) after it went private = %#v, %v", access, err)
	}
}

func TestAcctOneEventIsServedOnlyToWhoMaySeeIt(t *testing.T) {
	f := newRolesFixture(t, "acct-event-by-id")
	cursor := f.lastEventID(t, f.crew.ID)
	note, err := f.database.TestingSeedNote(f.ctx, f.crew.ID, f.space.ID, "Diary", SpaceResourceAudience{}, "", VisibilityPrivate)
	if err != nil {
		t.Fatal(err)
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.crew.ID, cursor, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var eventID int64
	for _, event := range events {
		if event.EventType == "note.created" && event.EntityID == note.ID {
			eventID = event.ID
		}
	}
	if eventID == 0 {
		t.Fatalf("the creator has no note.created for the private note: %#v", events)
	}
	if event, err := f.database.EventByIDForUser(f.ctx, f.crew.ID, eventID); err != nil || event.EntityID != note.ID {
		t.Fatalf("EventByIDForUser(creator) = %#v, %v", event, err)
	}
	for _, other := range []*User{f.owner, f.rest} {
		if event, err := f.database.EventByIDForUser(f.ctx, other.ID, eventID); !errors.Is(err, ErrSpaceNotFound) || event != nil {
			t.Fatalf("EventByIDForUser(%s) = %#v, %v; want ErrSpaceNotFound", other.Email, event, err)
		}
	}
}

func TestMissingNoteIdentifiersGiveNoAccess(t *testing.T) {
	f := newRolesFixture(t, "acct-note-inputs")
	for _, pair := range [][2]string{{"", "note_x"}, {f.crew.ID, ""}} {
		if access, err := f.database.NoteAccessFor(f.ctx, pair[0], pair[1]); err != nil || access != (NoteAccess{}) {
			t.Fatalf("NoteAccessFor(%q, %q) = %#v, %v; want no access", pair[0], pair[1], access, err)
		}
	}
}
