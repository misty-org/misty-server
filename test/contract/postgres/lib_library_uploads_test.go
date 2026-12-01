package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func TestLibANotePictureCannotLandOnAnArchivedNote(t *testing.T) {
	fixture := newNoteFixture(t, "lib-note-archive")
	digest := strings.Repeat("d", 64)
	upload, err := fixture.database.CreateNoteAssetUpload(fixture.ctx, fixture.member, fixture.note.ID, "map.png", "image/png", 300, digest,
		"library/lib-map", "lib-map-token", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.SetLibraryUploadState(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, "lib-map-token", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.creator, fixture.note.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.ValidateJournalUploadTarget(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, fixture.note.ID); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("validating against an archived note = %v", err)
	}
	if _, err := fixture.database.CompleteLibraryUpload(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, "lib-map-token", 300, digest, "image/png", nil); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("finishing a picture for an archived note = %v", err)
	}
	if assets := count(t, fixture.database, `SELECT count(*) FROM space_note_assets WHERE note_id=$1`, fixture.note.ID); assets != 0 {
		t.Fatalf("assets after a refused finish = %d", assets)
	}
	if err := fixture.database.SetSpaceNoteArchived(fixture.ctx, fixture.creator, fixture.note.ID, false); err != nil {
		t.Fatal(err)
	}
	done, err := fixture.database.CompleteLibraryUpload(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, "lib-map-token", 300, digest, "image/png", nil)
	if err != nil || done.NoteAsset == nil || done.Attachment != nil {
		t.Fatalf("finishing after the note came back = %#v, %v", done, err)
	}
	again, err := fixture.database.CompleteLibraryUpload(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, "lib-map-token", 300, digest, "image/png", nil)
	if err != nil || again.NoteAsset == nil || again.NoteAsset.ID != done.NoteAsset.ID || again.File.ID != done.File.ID || again.NoteAsset.ByteSize != 300 {
		t.Fatalf("finishing twice = %#v, %v; want the same picture", again, err)
	}
	assets, err := fixture.database.NoteAssets(fixture.ctx, fixture.owner, fixture.note.ID)
	if err != nil || len(assets) != 1 || assets[0].ID != done.NoteAsset.ID {
		t.Fatalf("NoteAssets() = %#v, %v", assets, err)
	}
	download, err := fixture.database.NoteAssetDownload(fixture.ctx, fixture.creator, fixture.note.ID, done.NoteAsset.ID)
	if err != nil || download.ObjectKey != "library/lib-map" || download.Filename != "map.png" {
		t.Fatalf("NoteAssetDownload() = %#v, %v", download, err)
	}
	if err := fixture.database.ValidateJournalUploadTarget(fixture.ctx, fixture.member, fixture.spaceID, upload.ID, ""); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("validating a note picture as a chat upload = %v", err)
	}
}

func TestLibUnknownUploadsAreNotFound(t *testing.T) {
	f := newUploadFixture(t, "lib_unknown_upload")
	if _, err := f.database.CompleteLibraryUpload(f.ctx, f.owner.ID, f.space.ID, "upload_missing", "token", 1, strings.Repeat("1", 64), "text/plain", nil); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("finishing an unknown upload = %v", err)
	}
	if err := f.database.ValidateJournalUploadTarget(f.ctx, f.owner.ID, f.space.ID, "upload_missing", ""); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("validating an unknown upload = %v", err)
	}
	mine := f.upload(t, "mine", "2", 40)
	if err := f.database.ValidateJournalUploadTarget(f.ctx, f.guest.ID, f.space.ID, mine.ID, ""); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("validating someone else's upload = %v", err)
	}
	if err := f.database.ValidateJournalUploadTarget(f.ctx, f.owner.ID, f.space.ID, mine.ID, ""); err != nil {
		t.Fatalf("validating one's own chat upload = %v", err)
	}
}

func TestLibAStaleDeduplicationReplacementIsRefused(t *testing.T) {
	f := newUploadFixture(t, "lib_dedup_stale")
	createTestImage(t, f.database, f.owner.ID, f.space.ID, "first.jpg", "8")
	upload := f.upload(t, "second", "8", 128)
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.owner.ID, f.space.ID, upload.ID, "token-second", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.ReplaceMissingLibraryUploadDeduplicationObject(f.ctx, f.owner.ID, f.space.ID, upload.ID, "library/never-there"); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("replacing a key the blob doesn't have = %v", err)
	}
	if key := text(t, f.database, `SELECT r2_object_key FROM library_blobs WHERE sha256=$1 AND lifecycle_state='ready'`, strings.Repeat("8", 64)); key != "library/image-8" {
		t.Fatalf("blob key = %s, want it untouched", key)
	}
	if key, err := f.database.LibraryUploadDeduplicationObjectKey(f.ctx, f.owner.ID, f.space.ID, upload.ID); err != nil || key != "library/image-8" {
		t.Fatalf("LibraryUploadDeduplicationObjectKey() = %q, %v", key, err)
	}
	pending, err := f.database.LibraryInterruptedFinalizations(f.ctx, 0)
	if err != nil || len(pending) != 1 || pending[0].ObjectKey != "library/second" || pending[0].Source != "upload" || pending[0].ByteSize != 128 {
		t.Fatalf("LibraryInterruptedFinalizations() = %#v, %v", pending, err)
	}
}

func TestLibArtifactPurposeLibraryUploadsNeedArtifactRights(t *testing.T) {
	f := newArtifactsFixture(t, "lib-purpose")
	digest := artifactDigest("through the library")
	everyone := f.everyone(t)
	kept := []string{}
	for _, held := range everyone.Permissions {
		if held != spaces.PermissionArtifactsWrite {
			kept = append(kept, held)
		}
	}
	writer := f.role(t, "Writers", spaces.PermissionArtifactsWrite)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{writer.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &kept}); err != nil {
		t.Fatal(err)
	}
	start := func(userID, name string) (*LibraryUpload, error) {
		return f.database.CreateLibraryUpload(f.ctx, userID, f.space.ID, UploadPurposeArtifact, name, "text/plain", 19, digest, "library/"+name, "token-"+name, time.Now().Add(time.Hour))
	}
	if _, err := start(f.rest.ID, "rest"); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("an artifact upload without artifacts.write = %v", err)
	}
	upload, err := start(f.crew.ID, "crew")
	if err != nil || upload.Purpose != UploadPurposeArtifact {
		t.Fatalf("an artifact upload by a writer = %#v, %v", upload, err)
	}
	if _, err := f.database.SetLibraryUploadState(f.ctx, f.crew.ID, f.space.ID, upload.ID, "token-crew", "initiated", "uploaded_unverified"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CompleteLibraryUpload(f.ctx, f.crew.ID, f.space.ID, upload.ID, "token-crew", 19, digest, "text/plain", nil); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("finishing an artifact upload as an attachment = %v", err)
	}
	made, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "via-library.md", UploadID: upload.ID})
	if err != nil || made.Artifact.BlobKey != "library/crew" || made.Artifact.Size != 19 {
		t.Fatalf("an artifact from a library upload = %+v, %v", made, err)
	}
	if usage := f.usage(t); usage.SpaceReservedBytes != 0 || usage.SpaceUsedBytes != 19 {
		t.Fatalf("usage = %+v", usage)
	}
}
