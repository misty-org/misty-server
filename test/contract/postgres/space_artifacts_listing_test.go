package db

import (
	"errors"
	"slices"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactsPageNewestFirstWithoutRepeats(t *testing.T) {
	f := newArtifactsFixture(t, "pages")
	made := []string{}
	for _, name := range []string{"a.md", "b.md", "c.md", "d.md", "e.md"} {
		made = append(made, f.create(t, f.crew.ID, name, "content of "+name).ID)
	}
	seen := []string{}
	cursor := ""
	for pages := 0; ; pages++ {
		page, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, artifact := range page.Artifacts {
			seen = append(seen, artifact.ID)
		}
		if page.NextCursor == "" {
			if pages != 2 || len(page.Artifacts) != 1 {
				t.Fatalf("last page %d holds %d", pages, len(page.Artifacts))
			}
			break
		}
		cursor = page.NextCursor
	}
	slices.Reverse(made)
	if !slices.Equal(seen, made) {
		t.Fatalf("pages = %v, want newest first %v", seen, made)
	}

	if _, err := f.database.RenameArtifact(f.ctx, f.rest.ID, f.space.ID, made[4], "a renamed.md"); err != nil {
		t.Fatal(err)
	}
	top, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{Limit: 1})
	if err != nil || len(top.Artifacts) != 1 || top.Artifacts[0].ID != made[4] || top.Artifacts[0].Name != "a renamed.md" {
		t.Fatalf("a renamed artifact should lead: %+v, %v", top, err)
	}
	all, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{})
	if err != nil || len(all.Artifacts) != 5 || all.NextCursor != "" {
		t.Fatalf("the default page = %d artifacts, cursor %q, %v", len(all.Artifacts), all.NextCursor, err)
	}
	for _, bad := range []ArtifactFilter{{Limit: -1}, {Limit: MaxArtifactPage + 1}, {Cursor: "!!"}, {Cursor: "bm90LWEtY3Vyc29y"}, {ThreadID: "bad\x00thread"}} {
		if _, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("Artifacts(%+v) = %v", bad, err)
		}
	}
}

func TestArtifactsFilterByTheThreadThatMadeThem(t *testing.T) {
	f := newArtifactsFixture(t, "threads")
	input := func(name, thread string) ArtifactCreateInput {
		return ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: name, MIME: "Text/Markdown; charset=utf-8",
			ThreadID: thread, Path: "notes/" + name, UploadID: f.landedUpload(t, f.crew.ID, name)}
	}
	first, err := f.database.CreateArtifact(f.ctx, input("one.md", "thread-1"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Artifact.MIME != "text/markdown" || first.Artifact.ThreadID != "thread-1" || first.Artifact.Path != "notes/one.md" {
		t.Fatalf("created = %+v", first.Artifact)
	}
	if _, err := f.database.CreateArtifact(f.ctx, input("two.md", "thread-2")); err != nil {
		t.Fatal(err)
	}
	page, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{ThreadID: "thread-1"})
	if err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].ID != first.Artifact.ID {
		t.Fatalf("thread-1's artifacts = %+v, %v", page, err)
	}
	if none, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{AgentID: "nobody"}); err != nil || len(none.Artifacts) != 0 {
		t.Fatalf("an agent with no artifacts = %+v, %v", none, err)
	}
}

func TestArtifactCreateIsIdempotentAndValidated(t *testing.T) {
	f := newArtifactsFixture(t, "create")
	id := newArtifactID()
	in := ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: id, Name: "  café.md  ", UploadID: f.landedUpload(t, f.crew.ID, "body")}
	made, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || made.Artifact.Name != "café.md" {
		t.Fatalf("CreateArtifact() = %+v, %v", made, err)
	}
	retry, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || retry.Created || retry.Artifact.ID != id || retry.Artifact.VersionCount != 1 {
		t.Fatalf("a retried create = %+v, %v", retry, err)
	}
	other := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Elsewhere")
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, ArtifactCreateInput{UserID: f.stranger.ID, SpaceID: other.ID, ID: id, Name: "x.md"}, made.Artifact.BlobKey, made.Artifact.SHA256, made.Artifact.Size); !errors.Is(err, ErrArtifactIDTaken) {
		t.Fatalf("an id taken in another Space = %v", err)
	}
	for _, bad := range []ArtifactCreateInput{
		{ID: "art_x", Name: "x.md"},
		{ID: newArtifactID(), Name: "a/b.md"},
		{ID: newArtifactID(), Name: ".."},
		{ID: newArtifactID(), Name: "x‮.md"},
		{ID: newArtifactID(), Name: strings.Repeat("n", 300)},
		{ID: newArtifactID(), Name: "x.md", MIME: "not a mime"},
		{ID: newArtifactID(), Name: "x.md", AgentID: "no-such-agent"},
		{ID: newArtifactID(), Name: "x.md", ProjectID: "no-such-project"},
		{ID: newArtifactID(), Name: "x.md", ThreadID: strings.Repeat("t", 200)},
	} {
		bad.UserID, bad.SpaceID, bad.UploadID = f.crew.ID, f.space.ID, in.UploadID
		if _, err := f.database.CreateArtifact(f.ctx, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("CreateArtifact(%q,%q) = %v", bad.ID, bad.Name, err)
		}
	}
	if _, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "x.md"}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("a create without an upload = %v", err)
	}
	if _, err := f.database.RenameArtifact(f.ctx, f.crew.ID, f.space.ID, id, "bad/name"); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("renaming to a path = %v", err)
	}
	cursor := f.lastEventID(t, f.crew.ID)
	if same, err := f.database.RenameArtifact(f.ctx, f.crew.ID, f.space.ID, id, "café.md"); err != nil || same.Revision != made.Artifact.Revision {
		t.Fatalf("renaming to the same name = %+v, %v", same, err)
	}
	if events := f.artifactEvents(t, f.crew.ID, cursor); len(events) != 0 {
		t.Fatalf("an unchanged rename announced itself: %+v", events)
	}
}

func TestArtifactBlobSavesGuardAgainstStaleWrites(t *testing.T) {
	f := newArtifactsFixture(t, "blobs")
	content := "made on the server"
	key, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), artifactDigest(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), artifactDigest(content), int64(len(content))); err != nil || again != key {
		t.Fatalf("the same content got a second blob: %q %q %v", key, again, err)
	}
	if _, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), "short", 1); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an invalid digest = %v", err)
	}
	in := ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "server.md"}
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, in, NewArtifactObjectKey(), artifactDigest(content), int64(len(content))); !errors.Is(err, ErrArtifactBlobMissing) {
		t.Fatalf("an artifact from a blob that isn't stored = %v", err)
	}
	made, err := f.database.CreateArtifactFromBlob(f.ctx, in, key, artifactDigest(content), int64(len(content)))
	if err != nil || made.Artifact.BlobKey != key {
		t.Fatalf("CreateArtifactFromBlob() = %+v, %v", made, err)
	}

	next := "edited live"
	nextKey, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), artifactDigest(next), int64(len(next)))
	if err != nil {
		t.Fatal(err)
	}
	saved, version, err := f.database.SaveArtifactBlob(f.ctx, f.rest.ID, f.space.ID, made.Artifact.ID, nextKey, artifactDigest(next), int64(len(next)), made.Artifact.Revision, true)
	if err != nil || version != 2 || saved.CurrentVersion != 2 {
		t.Fatalf("SaveArtifactBlob() = %+v, %d, %v", saved, version, err)
	}
	var stale ArtifactStaleError
	if _, _, err := f.database.SaveArtifactBlob(f.ctx, f.crew.ID, f.space.ID, made.Artifact.ID, key, artifactDigest(content), int64(len(content)), made.Artifact.Revision, true); !errors.As(err, &stale) || stale.Revision != saved.Revision {
		t.Fatalf("a save from an old revision = %v", err)
	}
	kept, version, err := f.database.SaveArtifactBlob(f.ctx, f.crew.ID, f.space.ID, made.Artifact.ID, key, artifactDigest(content), int64(len(content)), 0, false)
	if err != nil || version != 3 || kept.CurrentVersion != 2 || kept.LastVersion != 3 || kept.VersionCount != 3 {
		t.Fatalf("a side save = %+v, %d, %v", kept, version, err)
	}

	orphan := "nobody keeps this"
	orphanKey, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), artifactDigest(orphan), int64(len(orphan)))
	if err != nil {
		t.Fatal(err)
	}
	retired, err := f.database.RetireArtifactBlobs(f.ctx, []string{key, nextKey, orphanKey})
	if err != nil || !slices.Equal(retired, []string{orphanKey}) {
		t.Fatalf("RetireArtifactBlobs() = %v, %v, want only the unused blob", retired, err)
	}
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "late.md"}, orphanKey, artifactDigest(orphan), int64(len(orphan))); !errors.Is(err, ErrArtifactBlobMissing) {
		t.Fatalf("an artifact from a retired blob = %v", err)
	}
}
