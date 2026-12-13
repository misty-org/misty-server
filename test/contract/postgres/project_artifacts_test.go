package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactsArePlainAndStayInTheirProject(t *testing.T) {
	roles := newRolesFixture(t, "artifact-plain")
	stranger, err := roles.database.CreateUser("artifact-plain-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	project, err := roles.makeProject(t, roles.crew, projectNamed("Plain"))
	if err != nil {
		t.Fatal(err)
	}
	roles.join(t, roles.crew, project.ID, roles.rest)
	f := artifactsFixture{rolesFixture: roles, stranger: stranger, project: project.ID}
	cursor := f.lastEventID(t, f.owner.ID)

	in := f.input(t, f.crew.ID, "plan.md", "first draft")
	in.Path = "launch"
	written, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || !written.Created {
		t.Fatalf("CreateArtifact() = %+v, %v", written, err)
	}
	made := written.Artifact
	if made.Name != "plan.md" || made.MIME != "text/markdown" || made.Path != "launch" || made.ProjectID != project.ID || made.LastVersion != 1 {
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
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if third := f.saveAt(t, f.crew.ID, made.ID, "third draft, after the removal", 3); third.CurrentVersion != 3 {
		t.Fatalf("a version after a member left = %+v", third)
	}
	if versions := f.versions(t, made.ID); len(versions) != 3 || versions[0].SavedByUserID != f.crew.ID || versions[1].SavedByUserID != f.rest.ID {
		t.Fatalf("versions = %+v", versions)
	}

	for who, user := range map[string]*User{"the removed member": f.rest, "a Space member outside the Project": f.owner} {
		if _, err := f.database.Artifact(f.ctx, user.ID, f.space.ID, made.ID); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s read the artifact: %v", who, err)
		}
		if _, _, err := f.database.ArtifactContent(f.ctx, user.ID, f.space.ID, made.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s read the artifact's content: %v", who, err)
		}
		name := "taken.md"
		if _, err := f.database.UpdateArtifact(f.ctx, user.ID, f.space.ID, made.ID, ArtifactPatch{Name: &name}); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s renamed the artifact: %v", who, err)
		}
		page, err := f.database.Artifacts(f.ctx, user.ID, f.space.ID, ArtifactFilter{})
		if err != nil || len(page.Artifacts) != 0 {
			t.Fatalf("%s listed %+v, %v", who, page, err)
		}
	}
	if _, err := f.database.Artifact(f.ctx, stranger.ID, f.space.ID, made.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger read the artifact: %v", err)
	}
	if events := f.artifactEvents(t, f.owner.ID, cursor); len(events) != 0 {
		t.Fatalf("a Space member outside the Project heard of its artifact: %+v", events)
	}
	if events := f.artifactEvents(t, f.crew.ID, cursor); len(events) == 0 {
		t.Fatal("a Project member heard nothing of its artifact")
	}
}
