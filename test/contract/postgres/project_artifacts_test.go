package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactsArePlainAndBelongToTheSpace(t *testing.T) {
	f := newArtifactsFixture(t, "plain")
	cursor := f.lastEventID(t, f.owner.ID)

	in := f.input(t, f.crew.ID, "plan.md", "first draft")
	in.Path = "launch"
	written, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || !written.Created {
		t.Fatalf("CreateArtifact() = %+v, %v", written, err)
	}
	made := written.Artifact
	if made.Name != "plan.md" || made.MIME != "text/markdown" || made.Path != "launch" || made.LastVersion != 1 {
		t.Fatalf("created = %+v", made)
	}
	if stored := text(t, f.database, `SELECT name||' '||mime||' '||path FROM space_artifacts WHERE id=$1`, made.ID); stored != "plan.md text/markdown launch" {
		t.Fatalf("the stored artifact = %q", stored)
	}

	var stale ArtifactStaleError
	if _, err := f.database.AddArtifactVersion(f.ctx, f.versionInput(t, f.rest.ID, made.ID, "a draft that skips ahead", 3)); !errors.As(err, &stale) || stale.Revision != 1 {
		t.Fatalf("a version that isn't the next one = %v", err)
	}
	if second := f.saveAt(t, f.rest.ID, made.ID, "second draft", 2); second.CurrentVersion != 2 || second.LastVersion != 2 {
		t.Fatalf("the next version = %+v", second)
	}

	if _, err := f.database.Artifact(f.ctx, f.owner.ID, f.space.ID, made.ID); err != nil {
		t.Fatalf("another Space member couldn't read the artifact: %v", err)
	}
	if _, err := f.database.Artifact(f.ctx, f.stranger.ID, f.space.ID, made.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the artifact: %v", err)
	}
	if events := f.artifactEvents(t, f.owner.ID, cursor); len(events) == 0 {
		t.Fatal("a Space member heard nothing of the artifact")
	}
}
