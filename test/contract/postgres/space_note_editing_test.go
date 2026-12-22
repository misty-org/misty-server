package db

import (
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (fixture noteFixture) noteEvents(t *testing.T, userID, noteID string) []string {
	t.Helper()
	events, _, err := fixture.database.SpaceEventsAfter(fixture.ctx, userID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, event := range events {
		if event.EntityID == noteID {
			out = append(out, event.EventType)
		}
	}
	return out
}

func TestArchivingIsForTheCreatorAndOwnerAndCanBeUndone(t *testing.T) {
	fixture := newNoteFixture(t, "note-archive")

	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.member, fixture.note.ID, true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member archived the note: %v", err)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.creator, fixture.note.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.creator, fixture.note.ID, true); err != nil {
		t.Fatalf("archiving twice: %v", err)
	}
	notes, err := fixture.database.AccessibleSpaceNotes(fixture.ctx, fixture.member, fixture.spaceID)
	if err != nil || containsNote(notes, fixture.note.ID) {
		t.Fatalf("archived note still listed = %#v, %v", notes, err)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.owner, fixture.note.ID, false); err != nil {
		t.Fatalf("the owner restored the note: %v", err)
	}
	if notes, err := fixture.database.AccessibleSpaceNotes(fixture.ctx, fixture.member, fixture.spaceID); err != nil || !containsNote(notes, fixture.note.ID) {
		t.Fatalf("restored note missing = %#v, %v", notes, err)
	}
	events := strings.Join(fixture.noteEvents(t, fixture.member, fixture.note.ID), ",")
	if strings.Count(events, "note.archived") != 1 || strings.Count(events, "note.restored") != 1 {
		t.Fatalf("events = %s, want one archive and one restore", events)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.owner, "note_missing", true); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("archiving a missing note: %v", err)
	}
	if err := fixture.database.DeleteSpaceNote(fixture.ctx, fixture.creator, fixture.note.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.creator, fixture.note.ID, false); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a deleted note came back: %v", err)
	}
}

func TestDeletingANoteAgainIsQuietOnlyForThoseWhoMayDeleteIt(t *testing.T) {
	fixture := newNoteFixture(t, "note-delete-again")
	if err := fixture.database.DeleteSpaceNote(fixture.ctx, fixture.creator, fixture.note.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.DeleteSpaceNote(fixture.ctx, fixture.creator, fixture.note.ID); err != nil {
		t.Fatalf("the creator deleting again = %v, want nothing", err)
	}
	if err := fixture.database.DeleteSpaceNote(fixture.ctx, fixture.owner, fixture.note.ID); err != nil {
		t.Fatalf("the owner deleting again = %v, want nothing", err)
	}
	if err := fixture.database.DeleteSpaceNote(fixture.ctx, fixture.member, fixture.note.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("another member deleting = %v, want not found", err)
	}
	if _, err := fixture.database.RequireNoteView(fixture.ctx, fixture.member, fixture.note.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a deleted note is still viewable: %v", err)
	}
}
