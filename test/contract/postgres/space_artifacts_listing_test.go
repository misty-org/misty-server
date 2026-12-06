package db

import (
	"bytes"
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

	renamed := sealedArtifactMeta(0, "a renamed.md")
	if _, err := f.database.SetArtifactMeta(f.ctx, f.rest.ID, f.space.ID, made[4], renamed); err != nil {
		t.Fatal(err)
	}
	top, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{Limit: 1})
	if err != nil || len(top.Artifacts) != 1 || top.Artifacts[0].ID != made[4] || !bytes.Equal(top.Artifacts[0].Meta, renamed) {
		t.Fatalf("an artifact with a new descriptor should lead: %+v, %v", top, err)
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
		in := f.input(t, f.crew.ID, name, name)
		in.ThreadID = thread
		return in
	}
	one := input("one.md", "thread-1")
	first, err := f.database.CreateArtifact(f.ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Artifact.Meta, one.Meta) || first.Artifact.MetaEpoch != 0 || first.Artifact.ThreadID != "thread-1" ||
		first.Artifact.ProjectID != f.project || first.Artifact.LastVersion != 1 {
		t.Fatalf("created = %+v", first.Artifact)
	}
	if _, err := f.database.CreateArtifact(f.ctx, input("two.md", "thread-2")); err != nil {
		t.Fatal(err)
	}
	page, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{ThreadID: "thread-1"})
	if err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].ID != first.Artifact.ID || !bytes.Equal(page.Artifacts[0].Meta, one.Meta) {
		t.Fatalf("thread-1's artifacts = %+v, %v", page, err)
	}
	if none, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{AgentID: "nobody"}); err != nil || len(none.Artifacts) != 0 {
		t.Fatalf("an agent with no artifacts = %+v, %v", none, err)
	}
}

func TestArtifactCreateIsIdempotentAndValidated(t *testing.T) {
	f := newArtifactsFixture(t, "create")
	in := f.input(t, f.crew.ID, "café.md", "body")
	id := in.ID
	made, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || !bytes.Equal(made.Artifact.Meta, sealedArtifactMeta(0, "café.md")) {
		t.Fatalf("CreateArtifact() = %+v, %v", made, err)
	}
	versions := f.versions(t, id)
	if len(versions) != 1 || versions[0].Epoch != 0 || versions[0].Version != 1 {
		t.Fatalf("versions = %+v", versions)
	}
	retry, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || retry.Created || retry.Artifact.ID != id || retry.Artifact.VersionCount != 1 {
		t.Fatalf("a retried create = %+v, %v", retry, err)
	}
	other := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Elsewhere")
	taken := ArtifactCreateInput{UserID: f.stranger.ID, SpaceID: other.ID, ID: id, Meta: in.Meta, Header: in.Header, UploadID: "upload_unknown"}
	if _, err := f.database.CreateArtifact(f.ctx, taken); !errors.Is(err, ErrArtifactIDTaken) {
		t.Fatalf("an id taken in another Space = %v", err)
	}
	for name, bad := range map[string]ArtifactCreateInput{
		"a malformed id":      {ID: "art_x"},
		"a plain descriptor":  {ID: newArtifactID(), Meta: []byte("plain name.md")},
		"a short descriptor":  {ID: newArtifactID(), Meta: []byte("MSD1")},
		"a content header":    {ID: newArtifactID(), Meta: sealedArtifactHeader(0)},
		"a huge descriptor":   {ID: newArtifactID(), Meta: sealedArtifactMeta(0, strings.Repeat("n", MaxArtifactMetaBytes))},
		"no header":           {ID: newArtifactID(), Header: []byte{}},
		"a plain header":      {ID: newArtifactID(), Header: []byte("plain text, no seal")},
		"a descriptor header": {ID: newArtifactID(), Header: sealedArtifactMeta(0, "")},
		"an unknown agent":    {ID: newArtifactID(), AgentID: "no-such-agent"},
		"an unknown project":  {ID: newArtifactID(), ProjectID: "no-such-project"},
		"a long thread":       {ID: newArtifactID(), ThreadID: strings.Repeat("t", 200)},
		"no project at all":   {ID: newArtifactID(), ProjectID: "-"},
	} {
		bad.UserID, bad.SpaceID, bad.UploadID = f.crew.ID, f.space.ID, in.UploadID
		if bad.Meta == nil {
			bad.Meta = in.Meta
		}
		if bad.Header == nil {
			bad.Header = in.Header
		}
		switch bad.ProjectID {
		case "":
			bad.ProjectID = f.project
		case "-":
			bad.ProjectID = ""
		}
		if _, err := f.database.CreateArtifact(f.ctx, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("CreateArtifact with %s = %v", name, err)
		}
	}
	noUpload := f.input(t, f.crew.ID, "x.md", "x")
	noUpload.UploadID = ""
	if _, err := f.database.CreateArtifact(f.ctx, noUpload); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("a create without an upload = %v", err)
	}
	for _, bad := range [][]byte{nil, []byte("bad/name"), sealedArtifactHeader(0)} {
		if _, err := f.database.SetArtifactMeta(f.ctx, f.crew.ID, f.space.ID, id, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("SetArtifactMeta(%q) = %v", bad, err)
		}
	}
	cursor := f.lastEventID(t, f.crew.ID)
	if same, err := f.database.SetArtifactMeta(f.ctx, f.crew.ID, f.space.ID, id, sealedArtifactMeta(0, "café.md")); err != nil || same.Revision != made.Artifact.Revision || !same.UpdatedAt.Equal(made.Artifact.UpdatedAt) {
		t.Fatalf("setting the same descriptor = %+v, %v", same, err)
	}
	if events := f.artifactEvents(t, f.crew.ID, cursor); len(events) != 0 {
		t.Fatalf("an unchanged descriptor announced itself: %+v", events)
	}
	renamed := sealedArtifactMeta(0, "renamed.md")
	changed, err := f.database.SetArtifactMeta(f.ctx, f.rest.ID, f.space.ID, id, renamed)
	if err != nil || !bytes.Equal(changed.Meta, renamed) || changed.UpdatedBy != f.rest.ID || changed.CurrentVersion != 1 {
		t.Fatalf("SetArtifactMeta() = %+v, %v", changed, err)
	}
	if events := f.artifactEvents(t, f.crew.ID, cursor); len(events) != 1 || events[0].EntityID != id {
		t.Fatalf("a new descriptor's events = %+v", events)
	}
}

func TestArtifactVersionsFollowTheLastOneAndRetriesChangeNothing(t *testing.T) {
	f := newArtifactsFixture(t, "stale")
	made := f.create(t, f.crew.ID, "plan.md", "first draft")
	second := f.save(t, f.rest.ID, made.ID, "second draft")
	if second.CurrentVersion != 2 || second.LastVersion != 2 {
		t.Fatalf("second = %+v", second)
	}
	retry := f.saveAt(t, f.rest.ID, made.ID, "second draft", 2)
	if retry.Revision != second.Revision || retry.VersionCount != 2 || retry.CurrentVersion != 2 {
		t.Fatalf("a retried save changed the artifact: %+v", retry)
	}
	for _, version := range []int64{2, 4} {
		var stale ArtifactStaleError
		_, err := f.database.AddArtifactVersion(f.ctx, f.versionInput(t, f.crew.ID, made.ID, "a racing draft", version))
		if !errors.As(err, &stale) || stale.Revision != 2 {
			t.Fatalf("a save at version %d = %v", version, err)
		}
	}
	for name, bad := range map[string]ArtifactVersionInput{
		"version one":    {Version: 1},
		"no version":     {Version: 0},
		"a plain header": {Version: 3, Header: []byte("not sealed at all")},
		"a meta header":  {Version: 3, Header: sealedArtifactMeta(0, "")},
		"no upload":      {Version: 3, UploadID: "-"},
	} {
		in := f.versionInput(t, f.crew.ID, made.ID, "a bad draft", bad.Version)
		if bad.Header != nil {
			in.Header = bad.Header
		}
		if bad.UploadID == "-" {
			in.UploadID = ""
		}
		if _, err := f.database.AddArtifactVersion(f.ctx, in); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("a save with %s = %v", name, err)
		}
	}
	if third := f.saveAt(t, f.crew.ID, made.ID, "third draft", 3); third.CurrentVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("the next version = %+v", third)
	}

	orphan := f.create(t, f.crew.ID, "orphan.md", "nobody keeps this")
	retire, err := f.database.DeleteArtifact(f.ctx, f.crew.ID, f.space.ID, orphan.ID)
	if err != nil || len(retire) != 1 {
		t.Fatalf("DeleteArtifact() = %v, %v", retire, err)
	}
	retired, err := f.database.RetireArtifactBlobs(f.ctx, []string{made.BlobKey, second.BlobKey, retire[0]})
	if err != nil || !slices.Equal(retired, []string{orphan.BlobKey}) {
		t.Fatalf("RetireArtifactBlobs() = %v, %v, want only the unused blob", retired, err)
	}
	late := f.input(t, f.crew.ID, "late.md", "nobody keeps this")
	if _, err := f.database.CreateArtifact(f.ctx, late); err != nil {
		t.Fatalf("an artifact from content whose blob was retired = %v", err)
	}
}
