package db

import (
	"errors"
	"slices"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f artifactsFixture) libStart(t *testing.T, userID, content string) *ArtifactUploadStart {
	t.Helper()
	start, err := f.database.StartArtifactUpload(f.ctx, userID, f.space.ID, artifactDigest(content), int64(len(content)), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("StartArtifactUpload() error = %v", err)
	}
	return start
}

func TestLibTwoUploadsOfTheSameContentKeepOneBlob(t *testing.T) {
	f := newArtifactsFixture(t, "lib-race")
	content := "written twice at once"
	first := f.libStart(t, f.crew.ID, content)
	second := f.libStart(t, f.rest.ID, content)
	if first.Present || second.Present || first.Upload.ObjectKey == second.Upload.ObjectKey {
		t.Fatalf("two fresh uploads = %+v and %+v", first, second)
	}
	for _, landed := range []struct{ user, upload string }{{f.crew.ID, first.Upload.ID}, {f.rest.ID, second.Upload.ID}} {
		if err := f.database.MarkArtifactUploadLanded(f.ctx, landed.user, f.space.ID, landed.upload); err != nil {
			t.Fatal(err)
		}
	}
	made, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "a.md", UploadID: first.Upload.ID})
	if err != nil || len(made.DiscardKeys) != 0 || made.Artifact.BlobKey != first.Upload.ObjectKey {
		t.Fatalf("the first create = %+v, %v", made, err)
	}
	twin, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "b.md", UploadID: second.Upload.ID})
	if err != nil {
		t.Fatal(err)
	}
	if twin.Artifact.BlobKey != first.Upload.ObjectKey || !slices.Equal(twin.DiscardKeys, []string{second.Upload.ObjectKey}) {
		t.Fatalf("the second create = %+v, want the first blob kept and its own object discarded", twin)
	}
	usage := f.usage(t)
	if usage.SpaceReservedBytes != 0 || usage.SpaceUsedBytes != 2*int64(len(content)) {
		t.Fatalf("usage = %+v, want both artifacts counted and nothing held", usage)
	}
	if blobs := count(t, f.database, `SELECT count(*) FROM library_blobs WHERE sha256=$1 AND lifecycle_state='ready'`, artifactDigest(content)); blobs != 1 {
		t.Fatalf("ready blobs = %d, want one", blobs)
	}
	if state := text(t, f.database, `SELECT state FROM space_library_uploads WHERE id=$1`, second.Upload.ID); state != "deleted" {
		t.Fatalf("the losing upload = %s, want deleted", state)
	}
	again, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "c.md", UploadID: second.Upload.ID})
	if err != nil || again.Artifact.BlobKey != first.Upload.ObjectKey || len(again.DiscardKeys) != 0 {
		t.Fatalf("reusing the finished upload = %+v, %v", again, err)
	}
}

func TestLibAReadyUploadWhoseBlobWasRetiredIsRefused(t *testing.T) {
	f := newArtifactsFixture(t, "lib-retired")
	content := "kept by nobody"
	key := f.libBlob(t, content)
	start := f.libStart(t, f.crew.ID, content)
	if !start.Present || start.Upload.State != "ready" {
		t.Fatalf("starting stored content = %+v", start)
	}
	if usage := f.usage(t); usage.SpaceReservedBytes != 0 {
		t.Fatalf("content already stored reserved room: %+v", usage)
	}
	retired, err := f.database.RetireArtifactBlobs(f.ctx, []string{key})
	if err != nil || !slices.Equal(retired, []string{key}) {
		t.Fatalf("RetireArtifactBlobs() = %v, %v", retired, err)
	}
	if again, err := f.database.RetireArtifactBlobs(f.ctx, []string{key, key}); err != nil || len(again) != 0 {
		t.Fatalf("retiring twice = %v, %v", again, err)
	}
	if state := text(t, f.database, `SELECT state FROM space_library_uploads WHERE id=$1`, start.Upload.ID); state != "ready" {
		t.Fatalf("an upload pointing at the content under another key = %s", state)
	}
	_, err = f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "late.md", UploadID: start.Upload.ID})
	if !errors.Is(err, ErrArtifactBlobMissing) {
		t.Fatalf("an artifact from content that is gone = %v", err)
	}
	if page, err := f.database.Artifacts(f.ctx, f.crew.ID, f.space.ID, ArtifactFilter{}); err != nil || len(page.Artifacts) != 0 {
		t.Fatalf("artifacts after a refused create = %+v, %v", page, err)
	}
	fresh := f.libStart(t, f.crew.ID, content)
	if fresh.Present || fresh.Upload.State != "initiated" || fresh.Upload.ID == start.Upload.ID {
		t.Fatalf("restarting after the content was retired = %+v", fresh)
	}
}

func TestLibStartingStoredContentReleasesPendingUploads(t *testing.T) {
	f := newArtifactsFixture(t, "lib-supersede")
	content := "landed by someone else first"
	pending := f.libStart(t, f.rest.ID, content)
	if usage := f.usage(t); usage.SpaceReservedBytes != int64(len(content)) {
		t.Fatalf("reserved after a start = %+v", usage)
	}
	f.create(t, f.crew.ID, "theirs.md", content)
	present := f.libStart(t, f.rest.ID, content)
	if !present.Present || present.Upload.State != "ready" || len(present.Released) != 1 || present.Released[0].ID != pending.Upload.ID {
		t.Fatalf("starting content now stored = %+v", present)
	}
	if usage := f.usage(t); usage.SpaceReservedBytes != 0 {
		t.Fatalf("the superseded upload still holds room: %+v", usage)
	}
	if state := text(t, f.database, `SELECT state||':'||error_code FROM space_library_uploads WHERE id=$1`, pending.Upload.ID); state != "rejected:superseded" {
		t.Fatalf("the superseded upload = %s", state)
	}
	if err := f.database.MarkArtifactUploadLanded(f.ctx, f.rest.ID, f.space.ID, pending.Upload.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "x.md", UploadID: pending.Upload.ID}); !errors.Is(err, ErrArtifactUploadIncomplete) {
		t.Fatalf("an artifact from a superseded upload = %v", err)
	}
	reused := f.libStart(t, f.rest.ID, content)
	if reused.Upload.ID != present.Upload.ID || len(reused.Released) != 0 {
		t.Fatalf("starting it a third time = %+v, want the same ready upload", reused)
	}
}
