package db

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (fixture noteFixture) stranger(t *testing.T, prefix string) string {
	t.Helper()
	user, err := fixture.database.CreateUser(prefix+"-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}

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

func TestNoteContentEditsBelongToItsSpace(t *testing.T) {
	fixture := newNoteFixture(t, "note-edit-content")
	stranger := fixture.stranger(t, "note-edit-content")

	edited, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.member, fixture.note.ID, "  Launch day  ", "# Plan\n\nShip the **beta** on Friday")
	if err != nil {
		t.Fatalf("a member edited the note: %v", err)
	}
	if edited.TitleProjection != "Launch day" || !strings.Contains(edited.PlainTextProjection, "Ship the beta on Friday") || strings.Contains(edited.PlainTextProjection, "**") {
		t.Fatalf("edited note = %q / %q", edited.TitleProjection, edited.PlainTextProjection)
	}
	if edited.CollaborationRevision <= fixture.note.CollaborationRevision {
		t.Fatalf("revision = %d, want past %d", edited.CollaborationRevision, fixture.note.CollaborationRevision)
	}
	again, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.creator, fixture.note.ID, "Launch day", "Second pass")
	if err != nil || again.CollaborationRevision != edited.CollaborationRevision+1 {
		t.Fatalf("second edit = %#v, %v", again, err)
	}
	if _, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, stranger, fixture.note.ID, "Mine", "Taken"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a stranger edited the note: %v", err)
	}
	for _, title := range []string{"   ", strings.Repeat("t", 501)} {
		if _, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.member, fixture.note.ID, title, "Body"); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("title %d runes accepted: %v", len(title), err)
		}
	}
	if _, err := fixture.database.UpdateSpaceNoteContent(fixture.ctx, fixture.member, fixture.note.ID, "Long", strings.Repeat("x", 100_001)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an oversized body was accepted: %v", err)
	}
	read, err := fixture.database.SpaceNoteByID(fixture.ctx, fixture.owner, fixture.note.ID)
	if err != nil || read.MarkdownProjection != "Second pass" {
		t.Fatalf("SpaceNoteByID(owner) = %#v, %v", read, err)
	}
	if _, err := fixture.database.SpaceNoteByID(fixture.ctx, stranger, fixture.note.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a stranger read the note: %v", err)
	}
	if events := fixture.noteEvents(t, fixture.member, fixture.note.ID); strings.Count(strings.Join(events, ","), "note.projection.updated") != 2 {
		t.Fatalf("member saw %v, want two projection updates", events)
	}
}

func TestNoteTagsAreValidatedAndFindTheNote(t *testing.T) {
	fixture := newNoteFixture(t, "note-tags")
	stranger := fixture.stranger(t, "note-tags")

	if err := fixture.database.UpdateNoteSharedTags(fixture.ctx, fixture.member, fixture.note.ID, []string{"roadmap", "quarterly"}); err != nil {
		t.Fatalf("a member tagged the note: %v", err)
	}
	hits, err := fixture.database.SearchSpaceNotes(fixture.ctx, fixture.owner, fixture.spaceID, "quarterly", 20)
	if err != nil || len(hits) != 1 || hits[0].ID != fixture.note.ID {
		t.Fatalf("search by tag = %#v, %v", hits, err)
	}
	if err := fixture.database.UpdateNoteSharedTags(fixture.ctx, fixture.member, fixture.note.ID, nil); err != nil {
		t.Fatalf("clearing tags: %v", err)
	}
	if hits, err := fixture.database.SearchSpaceNotes(fixture.ctx, fixture.owner, fixture.spaceID, "quarterly", 20); err != nil || len(hits) != 0 {
		t.Fatalf("cleared tag still found = %#v, %v", hits, err)
	}
	tooMany := make([]string, 51)
	for index := range tooMany {
		tooMany[index] = "tag"
	}
	for _, tags := range [][]string{tooMany, {""}, {strings.Repeat("t", 81)}} {
		if err := fixture.database.UpdateNoteSharedTags(fixture.ctx, fixture.member, fixture.note.ID, tags); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("tags %v accepted: %v", len(tags), err)
		}
	}
	if err := fixture.database.UpdateNoteSharedTags(fixture.ctx, stranger, fixture.note.ID, []string{"mine"}); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a stranger tagged the note: %v", err)
	}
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

func linkNotes(t *testing.T, fixture noteFixture, sourceID, targetID string) {
	t.Helper()
	if err := fixture.database.SpaceTx(fixture.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fixture.ctx, `INSERT INTO space_note_links(source_note_id,target_note_id) VALUES($1,$2)`, sourceID, targetID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func backlinkIDs(t *testing.T, fixture noteFixture, userID string) []string {
	t.Helper()
	links, err := fixture.database.SpaceNoteBacklinks(fixture.ctx, userID, fixture.note.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, link := range links {
		out = append(out, link.ID)
	}
	return out
}

func TestBacklinksShowOnlyLiveNotesTheReaderMaySee(t *testing.T) {
	fixture := newNoteFixture(t, "note-backlinks")
	stranger := fixture.stranger(t, "note-backlinks")
	everyone := SpaceResourceAudience{Kind: SpaceAudienceSpace}
	open, err := fixture.database.CreateSpaceNoteWithVisibility(fixture.ctx, fixture.member, fixture.spaceID, "Open plan", everyone, "", "public")
	if err != nil {
		t.Fatal(err)
	}
	private, err := fixture.database.CreateSpaceNoteWithVisibility(fixture.ctx, fixture.member, fixture.spaceID, "Salary thoughts", everyone, "", "private")
	if err != nil {
		t.Fatal(err)
	}
	archived, err := fixture.database.CreateSpaceNote(fixture.ctx, fixture.owner, fixture.spaceID, "Old plan")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{open.ID, private.ID, archived.ID} {
		linkNotes(t, fixture, source, fixture.note.ID)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.owner, archived.ID, true); err != nil {
		t.Fatal(err)
	}

	if got := backlinkIDs(t, fixture, fixture.creator); !sameStrings(got, []string{open.ID}) {
		t.Fatalf("creator's backlinks = %v, want only the open note", got)
	}
	if got := backlinkIDs(t, fixture, fixture.member); len(got) != 2 {
		t.Fatalf("the private note's author sees %v, want the open and private notes", got)
	}
	note, err := fixture.database.SpaceNoteByID(fixture.ctx, fixture.creator, fixture.note.ID)
	if err != nil || note.BacklinkCount != 1 {
		t.Fatalf("creator's backlink count = %#v, %v", note, err)
	}
	if _, err := fixture.database.SpaceNoteBacklinks(fixture.ctx, stranger, fixture.note.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("a stranger read backlinks: %v", err)
	}
}
