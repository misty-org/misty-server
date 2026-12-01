package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

const libLevels = `{"thresholds":[2],"storage_bytes_per_boost":0,"levels":[
	{"upload_bytes":16},
	{"storage_bytes":40,"upload_bytes":16}]}`

func TestLibSpaceUploadLimitHoldsForEveryArtifactPath(t *testing.T) {
	t.Setenv("MISTY_SPACE_LEVELS", libLevels)
	f := newArtifactsFixture(t, "lib-levels")
	big := strings.Repeat("b", 24)
	digest, size := artifactDigest(big), int64(len(big))
	if _, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, digest, size, time.Now().Add(time.Hour)); !errors.Is(err, ErrSpaceUploadLimit) {
		t.Fatalf("an upload past the Space's limit = %v", err)
	}
	roomy := int64(64)
	if err := f.database.SetAccountLimits(f.ctx, f.crew.ID, AccountLimits{UploadBytes: &roomy}); err != nil {
		t.Fatal(err)
	}
	made := f.create(t, f.crew.ID, "big.md", big)
	small := f.create(t, f.rest.ID, "small.md", "small")

	in := ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "copy.md"}
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, in, made.BlobKey, digest, size); !errors.Is(err, ErrSpaceUploadLimit) {
		t.Fatalf("a server-made artifact past the limit = %v", err)
	}
	if _, _, err := f.database.SaveArtifactBlob(f.ctx, f.rest.ID, f.space.ID, small.ID, made.BlobKey, digest, size, small.Revision, true); !errors.Is(err, ErrSpaceUploadLimit) {
		t.Fatalf("a server-made save past the limit = %v", err)
	}
	if got := f.versions(t, small.ID); len(got) != 1 {
		t.Fatalf("a refused save left versions: %+v", got)
	}

	other := strings.Repeat("o", 24)
	upload := f.landedUpload(t, f.crew.ID, other)
	if err := f.database.SetAccountLimits(f.ctx, f.crew.ID, AccountLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "other.md", UploadID: upload}); !errors.Is(err, ErrSpaceUploadLimit) {
		t.Fatalf("finishing an upload after the allowance went = %v", err)
	}

	note, err := f.database.CreateSpaceNote(f.ctx, f.rest.ID, f.space.ID, "Pictures")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateNoteAssetUpload(f.ctx, f.rest.ID, note.ID, "big.png", "image/png", size, digest, "library/lib-note-big", "lib-note-token", time.Now().Add(time.Hour)); !errors.Is(err, ErrSpaceUploadLimit) {
		t.Fatalf("a note picture past the limit = %v", err)
	}
	if _, err := f.database.CreateNoteAssetUpload(f.ctx, f.rest.ID, note.ID, "small.png", "image/png", 8, digest, "library/lib-note-small", "lib-note-token-2", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("a note picture under the limit = %v", err)
	}
}

func TestLibABoostedSpaceCountsEveryCopyAgainstItsStorage(t *testing.T) {
	t.Setenv("MISTY_SPACE_LEVELS", libLevels)
	f := newArtifactsFixture(t, "lib-boosted")
	content := strings.Repeat("c", 16)
	made := f.create(t, f.crew.ID, "first.md", content)
	for _, booster := range []string{f.owner.ID, f.crew.ID} {
		if err := f.database.SetSpaceBoosts(f.ctx, f.space.ID, booster, 1); err != nil {
			t.Fatal(err)
		}
	}
	second := f.create(t, f.rest.ID, "second.md", content)
	if second.BlobKey != made.BlobKey {
		t.Fatalf("a copy got its own blob: %q vs %q", second.BlobKey, made.BlobKey)
	}
	start := f.libStart(t, f.rest.ID, content)
	if !start.Present {
		t.Fatalf("stored content = %+v", start)
	}
	_, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "third.md", UploadID: start.Upload.ID})
	if !errors.Is(err, ErrSpaceStorageLimit) {
		t.Fatalf("a third copy past the Space's 40 bytes = %v", err)
	}
	if _, err := f.database.StartArtifactUpload(f.ctx, f.rest.ID, f.space.ID, artifactDigest("new bytes!"), 10, time.Now().Add(time.Hour)); !errors.Is(err, ErrSpaceStorageLimit) {
		t.Fatalf("new content past the Space's storage = %v", err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.rest.ID, f.space.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	third, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "third.md", UploadID: start.Upload.ID})
	if err != nil || third.Artifact.BlobKey != made.BlobKey {
		t.Fatalf("a copy once room was freed = %+v, %v", third, err)
	}
	if usage := f.usage(t); usage.SpaceUsedBytes != 32 {
		t.Fatalf("used = %d, want two copies", usage.SpaceUsedBytes)
	}
}
