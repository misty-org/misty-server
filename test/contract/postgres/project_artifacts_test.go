package db

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestArtifactsAreSealedAndRefusedUnderAnOldEpoch(t *testing.T) {
	roles := newRolesFixture(t, "artifact-seal")
	stranger, err := roles.database.CreateUser("artifact-seal-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	crewDevice, restDevice := newKeyDevice(11), newKeyDevice(12)
	roles.confirmSelf(t, roles.crew, crewDevice)
	roles.confirmSelf(t, roles.rest, restDevice)
	project, err := roles.database.CreateSpaceProject(roles.ctx, roles.crew.ID, roles.space.ID, SpaceProjectInput{Name: words("Sealed")})
	if err != nil {
		t.Fatal(err)
	}
	roles.join(t, roles.crew, project.ID, roles.rest)
	f := artifactsFixture{rolesFixture: roles, stranger: stranger, project: project.ID}
	cursor := f.lastEventID(t, f.owner.ID)

	in := f.input(t, f.crew.ID, `{"name":"plan.md","mime":"text/markdown"}`, "sealed first draft")
	for name, bad := range map[string]func(*ArtifactCreateInput){
		"a plain descriptor":   func(in *ArtifactCreateInput) { in.Meta = []byte(`{"name":"plan.md"}`) },
		"a plain header":       func(in *ArtifactCreateInput) { in.Header = []byte("# plan, not sealed") },
		"a descriptor header":  func(in *ArtifactCreateInput) { in.Header = sealedArtifactMeta(0, "") },
		"a future descriptor":  func(in *ArtifactCreateInput) { in.Meta = sealedArtifactMeta(1, "plan.md") },
		"a future content key": func(in *ArtifactCreateInput) { in.Header = sealedArtifactHeader(1) },
	} {
		attempt := in
		bad(&attempt)
		_, err := f.database.CreateArtifact(f.ctx, attempt)
		want := ErrLibraryInvalid
		if name == "a future descriptor" || name == "a future content key" {
			want = ErrEpochRefused
		}
		if !errors.Is(err, want) {
			t.Fatalf("CreateArtifact with %s = %v, want %v", name, err, want)
		}
	}
	written, err := f.database.CreateArtifact(f.ctx, in)
	if err != nil || !written.Created {
		t.Fatalf("CreateArtifact() = %+v, %v", written, err)
	}
	made := written.Artifact
	if !bytes.Equal(made.Meta, in.Meta) || made.MetaEpoch != 0 || made.ProjectID != project.ID || made.LastVersion != 1 {
		t.Fatalf("created = %+v", made)
	}
	if stored := text(t, f.database, `SELECT encode(meta,'hex') FROM space_artifacts WHERE id=$1`, made.ID); stored != hex.EncodeToString(in.Meta) {
		t.Fatalf("the stored descriptor = %s, want %x", stored, in.Meta)
	}
	if versions := f.versions(t, made.ID); len(versions) != 1 || versions[0].Epoch != 0 {
		t.Fatalf("versions = %+v", versions)
	}

	var stale ArtifactStaleError
	if _, err := f.database.AddArtifactVersion(f.ctx, f.versionInput(t, f.rest.ID, made.ID, "a draft that skips ahead", 3)); !errors.As(err, &stale) || stale.Revision != 1 {
		t.Fatalf("a version that isn't the next one = %v", err)
	}
	plain := f.versionInput(t, f.rest.ID, made.ID, "an unsealed draft", 2)
	plain.Header = []byte("an unsealed draft")
	if _, err := f.database.AddArtifactVersion(f.ctx, plain); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an unsealed version = %v", err)
	}
	if second := f.saveAt(t, f.rest.ID, made.ID, "sealed second draft", 2); second.CurrentVersion != 2 || second.LastVersion != 2 {
		t.Fatalf("the next version = %+v", second)
	}

	if mine, err := f.database.ClaimProjectGenesis(f.ctx, f.crew.ID, crewDevice.id, project.ID); err != nil || !mine {
		t.Fatalf("ClaimProjectGenesis() = %v, %v", mine, err)
	}
	if err := f.database.PublishKeyPackages(f.ctx, f.rest.ID, restDevice.id, [][]byte{[]byte("kp")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.ClaimKeyPackage(f.ctx, f.crew.ID, crewDevice.id, project.ID, f.rest.ID, restDevice.id); err != nil {
		t.Fatal(err)
	}
	if epoch, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewDevice.id, project.ID, MLSCommit{Epoch: 0, Commit: []byte("c1"), History: []byte("h1"),
		Welcomes: []MLSWelcome{{UserID: f.rest.ID, DeviceID: restDevice.id, Payload: []byte("w1")}}}); err != nil || epoch != 1 {
		t.Fatalf("PostProjectCommit() = %d, %v", epoch, err)
	}
	third := f.versionInput(t, f.crew.ID, made.ID, "sealed under the first key", 3)
	third.Header = sealedArtifactHeader(1)
	if saved, err := f.database.AddArtifactVersion(f.ctx, third); err != nil || saved.Artifact.CurrentVersion != 3 {
		t.Fatalf("a version under the current key = %+v, %v", saved, err)
	}

	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []byte{0, 1} {
		old := f.versionInput(t, f.crew.ID, made.ID, "sealed under a key the removed member holds", 4)
		old.Header = sealedArtifactHeader(epoch)
		if _, err := f.database.AddArtifactVersion(f.ctx, old); !errors.Is(err, ErrEpochRefused) {
			t.Fatalf("a version under epoch %d after the removal = %v", epoch, err)
		}
		if _, err := f.database.SetArtifactMeta(f.ctx, f.crew.ID, f.space.ID, made.ID, sealedArtifactMeta(epoch, "renamed.md")); !errors.Is(err, ErrEpochRefused) {
			t.Fatalf("a descriptor under epoch %d after the removal = %v", epoch, err)
		}
		fresh := f.input(t, f.crew.ID, "new.md", "a new artifact under an old key")
		fresh.Meta, fresh.Header = sealedArtifactMeta(epoch, "new.md"), sealedArtifactHeader(epoch)
		if _, err := f.database.CreateArtifact(f.ctx, fresh); !errors.Is(err, ErrEpochRefused) {
			t.Fatalf("a new artifact under epoch %d after the removal = %v", epoch, err)
		}
	}
	if _, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewDevice.id, project.ID,
		MLSCommit{Epoch: 1, Commit: []byte("c2"), History: []byte("h2")}); err != nil {
		t.Fatal(err)
	}
	rotated := f.versionInput(t, f.crew.ID, made.ID, "sealed under the rotated key", 4)
	rotated.Header = sealedArtifactHeader(2)
	if saved, err := f.database.AddArtifactVersion(f.ctx, rotated); err != nil || saved.Artifact.CurrentVersion != 4 {
		t.Fatalf("a version under the rotated key = %+v, %v", saved, err)
	}
	renamed := sealedArtifactMeta(2, `{"name":"final plan.md"}`)
	described, err := f.database.SetArtifactMeta(f.ctx, f.crew.ID, f.space.ID, made.ID, renamed)
	if err != nil || !bytes.Equal(described.Meta, renamed) || described.MetaEpoch != 2 {
		t.Fatalf("a descriptor under the rotated key = %+v, %v", described, err)
	}
	if versions := f.versions(t, made.ID); len(versions) != 4 || versions[0].Epoch != 2 || versions[1].Epoch != 1 || versions[3].Epoch != 0 {
		t.Fatalf("versions after the rotation = %+v", versions)
	}
	stillOld := f.versionInput(t, f.crew.ID, made.ID, "late, under the old key", 5)
	stillOld.Header = sealedArtifactHeader(1)
	if _, err := f.database.AddArtifactVersion(f.ctx, stillOld); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a version under the old key after the rotation = %v", err)
	}

	for who, user := range map[string]*User{"the removed member": f.rest, "a Space member outside the Project": f.owner} {
		if _, err := f.database.Artifact(f.ctx, user.ID, f.space.ID, made.ID); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s read the artifact: %v", who, err)
		}
		if _, _, err := f.database.ArtifactContent(f.ctx, user.ID, f.space.ID, made.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s read the artifact's content: %v", who, err)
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
