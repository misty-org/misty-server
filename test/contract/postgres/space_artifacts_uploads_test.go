package db

import (
	"bytes"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactUploadsAreReusedReleasedAndDeduplicated(t *testing.T) {
	f := newArtifactsFixture(t, "uploads")
	soon, later := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	digest := artifactDigest("draft")
	for _, bad := range []struct {
		sha     string
		size    int64
		expires time.Time
	}{{"nope", 5, soon}, {digest, 0, soon}, {digest, MaxArtifactBytes + 1, soon}, {digest, 5, time.Now().Add(-time.Minute)}} {
		if _, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, bad.sha, bad.size, bad.expires); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("StartArtifactUpload(%q,%d) = %v", bad.sha, bad.size, err)
		}
	}

	first, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, digest, 5, soon)
	if err != nil || first.Present || first.Upload.State != "initiated" {
		t.Fatalf("first start = %+v, %v", first, err)
	}
	if reserved := f.usage(t).SpaceReservedBytes; reserved != 5 {
		t.Fatalf("reserved after a start = %d", reserved)
	}
	again, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, digest, 5, later)
	if err != nil || again.Upload.ID != first.Upload.ID || !again.Upload.ExpiresAt.Equal(later) || len(again.Released) != 0 {
		t.Fatalf("restarting the same content = %+v, %v", again, err)
	}
	if reserved := f.usage(t).SpaceReservedBytes; reserved != 5 {
		t.Fatalf("a restart reserved again: %d", reserved)
	}
	if _, err := f.database.ArtifactUploadByID(f.ctx, f.rest.ID, f.space.ID, first.Upload.ID); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("another member read the upload: %v", err)
	}
	mine, err := f.database.ArtifactUploadByID(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID)
	if err != nil || mine.SHA256 != digest || mine.Size != 5 || !mine.Pending() {
		t.Fatalf("ArtifactUploadByID() = %+v, %v", mine, err)
	}

	if err := f.database.SetArtifactUploadMultipart(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID, "", 5); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an empty multipart id = %v", err)
	}
	if err := f.database.SetArtifactUploadMultipart(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID, "mp-1", 5); err != nil {
		t.Fatal(err)
	}
	if err := f.database.SetArtifactUploadMultipart(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID, "mp-2", 5); !errors.Is(err, ErrLibraryConflict) {
		t.Fatalf("a second multipart id = %v", err)
	}
	if got, _ := f.database.ArtifactUploadByID(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID); got.MultipartUploadID != "mp-1" || got.PartSize != 5 {
		t.Fatalf("multipart = %+v", got)
	}

	early := ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ProjectID: f.project, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, "draft.md"), Header: sealedArtifactHeader(0), UploadID: first.Upload.ID}
	if _, err := f.database.CreateArtifact(f.ctx, early); !errors.Is(err, ErrArtifactUploadIncomplete) {
		t.Fatalf("an artifact from an upload that hasn't landed = %v", err)
	}
	if _, err := f.database.ArtifactUploadObject(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID); !errors.Is(err, ErrArtifactUploadIncomplete) {
		t.Fatalf("the object of an upload that hasn't landed = %v", err)
	}
	if err := f.database.MarkArtifactUploadLanded(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID); err != nil {
		t.Fatal(err)
	}
	if key, err := f.database.ArtifactUploadObject(f.ctx, f.crew.ID, f.space.ID, first.Upload.ID); err != nil || key != first.Upload.ObjectKey {
		t.Fatalf("the object of a landed upload = %q, %v, want %q", key, err, first.Upload.ObjectKey)
	}
	if _, err := f.database.ArtifactUploadObject(f.ctx, f.rest.ID, f.space.ID, first.Upload.ID); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("another member found the upload's object: %v", err)
	}
	if _, err := f.database.ArtifactUploadObject(f.ctx, f.stranger.ID, f.space.ID, first.Upload.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger found the upload's object: %v", err)
	}
	made, err := f.database.CreateArtifact(f.ctx, early)
	if err != nil || !made.Created || !bytes.Equal(made.Artifact.Meta, early.Meta) {
		t.Fatalf("CreateArtifact() = %+v, %v", made, err)
	}
	if usage := f.usage(t); usage.SpaceReservedBytes != 0 || usage.SpaceUsedBytes != 5 {
		t.Fatalf("usage after the upload landed = %+v", usage)
	}

	pending, err := f.database.StartArtifactUpload(f.ctx, f.rest.ID, f.space.ID, digest, 5, soon)
	if err != nil || !pending.Present || pending.Upload.State != "ready" {
		t.Fatalf("starting content already on the server = %+v, %v", pending, err)
	}
	if key, err := f.database.ArtifactUploadObject(f.ctx, f.rest.ID, f.space.ID, pending.Upload.ID); err != nil || key != made.Artifact.BlobKey {
		t.Fatalf("the object of content already on the server = %q, %v, want %q", key, err, made.Artifact.BlobKey)
	}
	twin, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ProjectID: f.project, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, "twin.md"), Header: sealedArtifactHeader(0), UploadID: pending.Upload.ID})
	if err != nil || twin.Artifact.BlobKey != made.Artifact.BlobKey {
		t.Fatalf("the same content stored twice: %+v, %v", twin, err)
	}
}

func TestRejectedArtifactUploadsGiveBackTheirRoom(t *testing.T) {
	f := newArtifactsFixture(t, "rejects")
	start, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, artifactDigest("lost"), 4, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.database.RejectArtifactUpload(f.ctx, f.crew.ID, f.space.ID, "upload_missing"); !errors.Is(err, ErrLibraryNotFound) {
		t.Fatalf("rejecting a missing upload = %v", err)
	}
	if err := f.database.RejectArtifactUpload(f.ctx, f.crew.ID, f.space.ID, start.Upload.ID); err != nil {
		t.Fatal(err)
	}
	if reserved := f.usage(t).SpaceReservedBytes; reserved != 0 {
		t.Fatalf("reserved after a reject = %d", reserved)
	}
	if err := f.database.RejectArtifactUpload(f.ctx, f.crew.ID, f.space.ID, start.Upload.ID); err != nil {
		t.Fatalf("rejecting twice = %v", err)
	}
	lost := ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ProjectID: f.project, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, "lost.md"), Header: sealedArtifactHeader(0), UploadID: start.Upload.ID}
	if _, err := f.database.CreateArtifact(f.ctx, lost); !errors.Is(err, ErrArtifactUploadIncomplete) {
		t.Fatalf("an artifact from a rejected upload = %v", err)
	}
	if _, err := f.database.ArtifactUploadObject(f.ctx, f.crew.ID, f.space.ID, start.Upload.ID); !errors.Is(err, ErrArtifactUploadIncomplete) {
		t.Fatalf("the object of a rejected upload = %v", err)
	}
	lost.ID, lost.UploadID = newArtifactID(), "upload_unknown"
	if _, err := f.database.CreateArtifact(f.ctx, lost); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an artifact from an unknown upload = %v", err)
	}
	if _, err := f.database.ArtifactUploadObject(f.ctx, f.crew.ID, f.space.ID, "upload_unknown"); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("the object of an unknown upload = %v", err)
	}
	fresh, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, artifactDigest("lost"), 4, time.Now().Add(time.Hour))
	if err != nil || fresh.Upload.ID == start.Upload.ID {
		t.Fatalf("a rejected upload was reused: %+v, %v", fresh, err)
	}
}

func TestArtifactsStopAtTheStorageLimit(t *testing.T) {
	f := newArtifactsFixture(t, "quota")
	made := f.create(t, f.owner.ID, "big.md", "twelve bytes")
	tight := int64(len("twelve bytes") + 2)
	if err := f.database.SetAccountLimits(f.ctx, f.owner.ID, AccountLimits{StorageBytes: &tight}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.StartArtifactUpload(f.ctx, f.owner.ID, f.space.ID, artifactDigest("too large"), 9, time.Now().Add(time.Hour)); !errors.Is(err, ErrLibraryQuota) {
		t.Fatalf("an upload past the limit = %v", err)
	}
	if err := f.database.SetAccountLimits(f.ctx, f.owner.ID, AccountLimits{}); err != nil {
		t.Fatal(err)
	}
	upload := f.landedUpload(t, f.owner.ID, "too large")
	if err := f.database.SetAccountLimits(f.ctx, f.owner.ID, AccountLimits{StorageBytes: &tight}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.owner.ID, SpaceID: f.space.ID, ArtifactID: made.ID,
		Version: 2, Header: sealedArtifactHeader(0), UploadID: upload}); err != nil {
		t.Fatalf("an upload whose room was already held = %v", err)
	}
	if again := f.saveAt(t, f.owner.ID, made.ID, "too large", 2); again.VersionCount != 2 || again.CurrentVersion != 2 {
		t.Fatalf("a retried save past the limit = %+v", again)
	}
	other := f.create(t, f.crew.ID, "small.md", "small")
	reused, err := f.database.StartArtifactUpload(f.ctx, f.owner.ID, f.space.ID, made.SHA256, made.Size, time.Now().Add(time.Hour))
	if err != nil || reused.Upload.State != "ready" {
		t.Fatalf("starting content already on the server = %+v, %v", reused, err)
	}
	if _, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.owner.ID, SpaceID: f.space.ID, ArtifactID: other.ID,
		Version: 2, Header: sealedArtifactHeader(0), UploadID: reused.Upload.ID}); !errors.Is(err, ErrLibraryQuota) {
		t.Fatalf("a save of stored content past the limit = %v", err)
	}
}

func TestMessagesCarryOnlyTheirSpacesArtifacts(t *testing.T) {
	f := newArtifactsFixture(t, "messages")
	plan := f.create(t, f.crew.ID, "plan.md", "the plan")
	notes := f.create(t, f.crew.ID, "notes.md", "the notes")
	content := []MessageSpan{{Type: "text", Text: "made these"}}
	message, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.crew.ID, f.space.ID, content, []string{notes.ID, plan.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(message.Artifacts) != 2 || message.Artifacts[0].ID != notes.ID || !bytes.Equal(message.Artifacts[1].Meta, sealedArtifactMeta(0, "plan.md")) || message.Artifacts[1].ProjectID != f.project || message.Artifacts[1].Size != int64(len("the plan")) {
		t.Fatalf("message artifacts = %+v", message.Artifacts)
	}
	other := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Other")
	if _, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.stranger.ID, other.ID, content, []string{plan.ID}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a message carrying another Space's artifact = %v", err)
	}
	if _, _, err := f.database.TestingCreateSpaceMessage(f.ctx, f.crew.ID, f.space.ID, content, []string{"art_bad"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a message carrying a malformed artifact id = %v", err)
	}
}
