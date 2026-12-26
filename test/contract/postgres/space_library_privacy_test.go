package db

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f artifactsFixture) place(t *testing.T, userID, name string, change func(*ArtifactCreateInput)) Artifact {
	t.Helper()
	in := f.input(t, userID, name, name)
	in.Shared = nil
	change(&in)
	written, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil {
		t.Fatalf("CreateArtifact(%s) error = %v", name, err)
	}
	return written.Artifact
}

func (f artifactsFixture) patch(userID, id string, patch ArtifactPatch) (*Artifact, error) {
	return f.database.UpdateArtifact(f.ctx, userID, f.space.ID, id, patch)
}

func (f artifactsFixture) patched(t *testing.T, userID, id string, patch ArtifactPatch) Artifact {
	t.Helper()
	made, err := f.patch(userID, id, patch)
	if err != nil {
		t.Fatalf("UpdateArtifact(%+v) error = %v", patch, err)
	}
	return *made
}

// sees checks the list, the item, its contents and its versions together.
func (f artifactsFixture) sees(t *testing.T, userID string, want bool, artifacts ...Artifact) {
	t.Helper()
	for _, trash := range []bool{false, true} {
		page, err := f.database.Artifacts(f.ctx, userID, f.space.ID, ArtifactFilter{Limit: MaxArtifactPage, Trash: trash})
		if err != nil {
			t.Fatal(err)
		}
		for _, artifact := range artifacts {
			listed := slices.ContainsFunc(page.Artifacts, func(a Artifact) bool { return a.ID == artifact.ID })
			if listed && (!want || trash) {
				t.Fatalf("%s is listed (trash %v)", artifact.Name, trash)
			}
			if want && !trash && !listed && artifact.PageID == "" {
				t.Fatalf("%s is not listed", artifact.Name)
			}
		}
	}
	for _, artifact := range artifacts {
		_, err := f.database.Artifact(f.ctx, userID, f.space.ID, artifact.ID)
		_, _, contentErr := f.database.ArtifactContent(f.ctx, userID, f.space.ID, artifact.ID, 1)
		_, versionsErr := f.database.ArtifactVersions(f.ctx, userID, f.space.ID, artifact.ID)
		for what, err := range map[string]error{"item": err, "content": contentErr, "versions": versionsErr} {
			if want && err != nil {
				t.Fatalf("%s: %s error = %v", artifact.Name, what, err)
			}
			if !want && !errors.Is(err, ErrArtifactNotFound) {
				t.Fatalf("%s: %s error = %v, want ErrArtifactNotFound", artifact.Name, what, err)
			}
		}
	}
}

func ptr[T any](value T) *T { return &value }

func inNotebook(id string) func(*ArtifactCreateInput) {
	return func(in *ArtifactCreateInput) { in.NotebookID = id }
}

func sharedNotebook(in *ArtifactCreateInput) { in.Notebook, in.Shared = true, ptr(true) }

func TestLibraryPagesArePrivateUntilTheirMakerSharesThem(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-loose")
	page := f.place(t, f.crew.ID, "Notes.page", func(*ArtifactCreateInput) {})
	if page.Shared || page.Open {
		t.Fatalf("a new page is open: %+v", page)
	}
	f.sees(t, f.crew.ID, true, page)
	// Not even the Space's owner knows it is there.
	f.sees(t, f.owner.ID, false, page)
	if _, err := f.patch(f.owner.ID, page.ID, ArtifactPatch{Shared: ptr(true)}); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("the owner shared it, error = %v", err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.owner.ID, f.space.ID, page.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("the owner deleted it, error = %v", err)
	}

	f.patched(t, f.crew.ID, page.ID, ArtifactPatch{Shared: ptr(true)})
	f.sees(t, f.owner.ID, true, page)
	if _, err := f.patch(f.owner.ID, page.ID, ArtifactPatch{Shared: ptr(false)}); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("somebody else closed it, error = %v", err)
	}
	f.patched(t, f.owner.ID, page.ID, ArtifactPatch{Name: ptr("Better notes.page")})
	f.patched(t, f.crew.ID, page.ID, ArtifactPatch{Shared: ptr(false)})
	f.sees(t, f.owner.ID, false, page)
}

func TestLibraryNotebooksDecideWhoSeesTheirPages(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-notebook")
	book := f.place(t, f.crew.ID, "Launch.notebook", sharedNotebook)
	follows := f.place(t, f.crew.ID, "Plan.page", inNotebook(book.ID))
	theirs := f.place(t, f.rest.ID, "Budget.xlsx", inNotebook(book.ID))
	secret := f.place(t, f.crew.ID, "Salaries.page", func(in *ArtifactCreateInput) { in.NotebookID, in.Shared = book.ID, ptr(false) })
	if !follows.Open || !theirs.Open || secret.Open {
		t.Fatalf("open = %v %v %v", follows.Open, theirs.Open, secret.Open)
	}
	f.sees(t, f.owner.ID, true, book, follows, theirs)
	f.sees(t, f.owner.ID, false, secret)

	// Made private, the notebook hides everything in it and gives back what others made.
	f.patched(t, f.crew.ID, book.ID, ArtifactPatch{Shared: ptr(false)})
	f.sees(t, f.owner.ID, false, book, follows, theirs, secret)
	f.sees(t, f.rest.ID, false, book, follows, secret)
	f.sees(t, f.crew.ID, true, book, follows, secret)
	f.sees(t, f.crew.ID, false, theirs)
	returned, err := f.database.Artifact(f.ctx, f.rest.ID, f.space.ID, theirs.ID)
	if err != nil || returned.NotebookID != "" || returned.Shared {
		t.Fatalf("returned page = %+v, %v", returned, err)
	}

	// Shared again, a page that follows opens with it and a private one doesn't.
	f.patched(t, f.crew.ID, book.ID, ArtifactPatch{Shared: ptr(true)})
	f.sees(t, f.owner.ID, true, book, follows)
	f.sees(t, f.owner.ID, false, secret, theirs)
}

func TestLibraryMovingNeverOpensAPage(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-move")
	open := f.place(t, f.crew.ID, "Open.notebook", sharedNotebook)
	closed := f.place(t, f.crew.ID, "Closed.notebook", func(in *ArtifactCreateInput) { in.Notebook = true })
	page := f.place(t, f.crew.ID, "Mine.page", inNotebook(closed.ID))

	moved := f.patched(t, f.crew.ID, page.ID, ArtifactPatch{NotebookID: &open.ID})
	if moved.Open {
		t.Fatal("moving opened a private page")
	}
	f.sees(t, f.owner.ID, false, page)
	moved = f.patched(t, f.crew.ID, page.ID, ArtifactPatch{Shared: ptr(true)})
	if !moved.Open {
		t.Fatal("the maker could not open it")
	}

	// Somebody else may move an open page, but not to where fewer people see it.
	hidden := f.place(t, f.owner.ID, "Hidden.notebook", func(in *ArtifactCreateInput) { in.Notebook = true })
	if _, err := f.patch(f.owner.ID, page.ID, ArtifactPatch{NotebookID: &hidden.ID}); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("moved into a private notebook, error = %v", err)
	}
	loose := f.patched(t, f.owner.ID, page.ID, ArtifactPatch{NotebookID: ptr("")})
	if !loose.Open || loose.NotebookID != "" {
		t.Fatalf("taken out = %+v", loose)
	}
	if _, err := f.patch(f.owner.ID, page.ID, ArtifactPatch{NotebookID: &closed.ID}); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("moved into a notebook they can't see, error = %v", err)
	}
	if _, err := f.patch(f.crew.ID, open.ID, ArtifactPatch{NotebookID: &closed.ID}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("a notebook in a notebook, error = %v", err)
	}
}

func TestLibraryTrashKeepsOthersPrivatePagesOutOfIt(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-trash")
	book := f.place(t, f.crew.ID, "Launch.notebook", sharedNotebook)
	page := f.place(t, f.crew.ID, "Plan.page", inNotebook(book.ID))
	secret := f.place(t, f.rest.ID, "Own.page", func(in *ArtifactCreateInput) { in.NotebookID, in.Shared = book.ID, ptr(false) })

	f.patched(t, f.crew.ID, book.ID, ArtifactPatch{Trashed: ptr(true)})
	kept, err := f.database.Artifact(f.ctx, f.rest.ID, f.space.ID, secret.ID)
	if err != nil || kept.Trashed() || kept.NotebookID != "" {
		t.Fatalf("somebody's private page went along: %+v, %v", kept, err)
	}
	if _, err := f.patch(f.crew.ID, page.ID, ArtifactPatch{Name: ptr("New.page")}); !errors.Is(err, ErrArtifactTrashed) {
		t.Fatalf("edited in Trash, error = %v", err)
	}
	trash, err := f.database.Artifacts(f.ctx, f.crew.ID, f.space.ID, ArtifactFilter{Limit: MaxArtifactPage, Trash: true})
	if err != nil || !slices.ContainsFunc(trash.Artifacts, func(a Artifact) bool { return a.ID == book.ID }) {
		t.Fatalf("Trash = %+v, %v", trash, err)
	}
	f.patched(t, f.crew.ID, book.ID, ArtifactPatch{Trashed: ptr(false)})
	f.sees(t, f.owner.ID, true, book, page)

	// After 30 days it is deleted for good, and nothing sooner.
	f.patched(t, f.crew.ID, book.ID, ArtifactPatch{Trashed: ptr(true)})
	if _, count, err := f.database.PurgeTrashedArtifacts(f.ctx, 100); err != nil || count != 0 {
		t.Fatalf("purged %d early, %v", count, err)
	}
	if _, err := f.database.Conn.ExecContext(f.ctx, `UPDATE space_artifacts SET trashed_at=NOW()-INTERVAL '31 days' WHERE trashed_at IS NOT NULL AND space_id=$1`, f.space.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.PurgeTrashedArtifacts(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	f.sees(t, f.crew.ID, false, book, page)
	f.sees(t, f.rest.ID, true, secret)
}

func TestLibraryFilesInsideAPageFollowIt(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-inside")
	page := f.place(t, f.crew.ID, "Notes.page", func(*ArtifactCreateInput) {})
	picture := f.place(t, f.crew.ID, "photo.png", func(in *ArtifactCreateInput) { in.PageID = page.ID })
	f.sees(t, f.owner.ID, false, picture)
	f.patched(t, f.crew.ID, page.ID, ArtifactPatch{Shared: ptr(true)})
	f.sees(t, f.owner.ID, true, picture)
	listed, err := f.database.Artifacts(f.ctx, f.crew.ID, f.space.ID, ArtifactFilter{Limit: MaxArtifactPage})
	if err != nil || slices.ContainsFunc(listed.Artifacts, func(a Artifact) bool { return a.ID == picture.ID }) {
		t.Fatalf("a picture inside a page is in the Library: %v", err)
	}
	if _, err := f.patch(f.crew.ID, picture.ID, ArtifactPatch{Shared: ptr(true)}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("it got a switch of its own, error = %v", err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.crew.ID, f.space.ID, page.ID); err != nil {
		t.Fatal(err)
	}
	f.sees(t, f.crew.ID, false, picture)
}

// seenEvents is everything the person's devices are told, as text.
func (f artifactsFixture) seenEvents(t *testing.T, userID string) string {
	t.Helper()
	replay, err := f.database.SpaceEventsReplay(f.ctx, userID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	said, err := json.Marshal(replay.Events)
	if err != nil {
		t.Fatal(err)
	}
	return string(said)
}

func TestLibraryPrivateNamesStayOutOfOthersEvents(t *testing.T) {
	f := newArtifactsFixture(t, "privacy-events")
	f.place(t, f.crew.ID, "Quiet-raise.page", func(*ArtifactCreateInput) {})
	for _, id := range []string{f.owner.ID, f.stranger.ID} {
		if strings.Contains(f.seenEvents(t, id), "Quiet-raise") {
			t.Fatal("a private page's name reached somebody else")
		}
	}
	if !strings.Contains(f.seenEvents(t, f.crew.ID), "Quiet-raise") {
		t.Fatal("its maker's other devices never heard of it")
	}
}
