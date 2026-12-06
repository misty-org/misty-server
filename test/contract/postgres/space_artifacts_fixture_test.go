package db

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

type artifactsFixture struct {
	rolesFixture
	stranger *User
	project  string
}

func newArtifactsFixture(t *testing.T, prefix string) artifactsFixture {
	t.Helper()
	f := newRolesFixture(t, "artifacts-"+prefix)
	stranger, err := f.database.CreateUser("artifacts-"+prefix+"-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return artifactsFixture{rolesFixture: f, stranger: stranger, project: f.sharedProject(t)}
}

func (f rolesFixture) sharedProject(t *testing.T) string {
	t.Helper()
	name := "Shared work"
	project, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatalf("CreateSpaceProject() error = %v", err)
	}
	for _, member := range []*User{f.crew, f.rest} {
		if _, err := f.database.AddProjectMember(f.ctx, f.owner.ID, f.space.ID, project.ID, member.ID, ProjectRoleMember); err != nil {
			t.Fatalf("AddProjectMember(%s) error = %v", member.Email, err)
		}
	}
	return project.ID
}

func artifactDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func newArtifactID() string { return "art_" + uuid.NewString() }

func sealedArtifactPart(magic string, epoch byte, body string) []byte {
	out := append([]byte(magic), 0, 0, 0, 0, 0, 0, 0, epoch)
	return append(out, body...)
}

func sealedArtifactMeta(epoch byte, body string) []byte {
	return sealedArtifactPart("MSD1", epoch, body)
}

func sealedArtifactBytes(epoch byte, body string) []byte {
	return sealedArtifactPart("MSA1", epoch, body)
}

func sealedArtifactHeader(epoch byte) []byte { return sealedArtifactBytes(epoch, "") }

func (f artifactsFixture) landedUpload(t *testing.T, userID, content string) string {
	t.Helper()
	start, err := f.database.StartArtifactUpload(f.ctx, userID, f.space.ID, artifactDigest(content), int64(len(content)), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("StartArtifactUpload() error = %v", err)
	}
	if start.Upload.State != "ready" {
		if err := f.database.MarkArtifactUploadLanded(f.ctx, userID, f.space.ID, start.Upload.ID); err != nil {
			t.Fatal(err)
		}
	}
	return start.Upload.ID
}

func (f artifactsFixture) input(t *testing.T, userID, name, content string) ArtifactCreateInput {
	t.Helper()
	return ArtifactCreateInput{
		UserID: userID, SpaceID: f.space.ID, ProjectID: f.project, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, name), Header: sealedArtifactHeader(0),
		UploadID: f.landedUpload(t, userID, content),
	}
}

func (f artifactsFixture) create(t *testing.T, userID, name, content string) Artifact {
	t.Helper()
	written, err := f.database.CreateArtifact(f.ctx, f.input(t, userID, name, content))
	if err != nil {
		t.Fatalf("CreateArtifact(%s) error = %v", name, err)
	}
	if !written.Created {
		t.Fatalf("CreateArtifact(%s) did not create", name)
	}
	return written.Artifact
}

func (f artifactsFixture) save(t *testing.T, userID, artifactID, content string) Artifact {
	t.Helper()
	artifact, err := f.database.Artifact(f.ctx, userID, f.space.ID, artifactID)
	if err != nil {
		t.Fatalf("Artifact() error = %v", err)
	}
	return f.saveAt(t, userID, artifactID, content, artifact.LastVersion+1)
}

func (f artifactsFixture) saveAt(t *testing.T, userID, artifactID, content string, version int64) Artifact {
	t.Helper()
	written, err := f.database.AddArtifactVersion(f.ctx, f.versionInput(t, userID, artifactID, content, version))
	if err != nil {
		t.Fatalf("AddArtifactVersion() error = %v", err)
	}
	return written.Artifact
}

func (f artifactsFixture) versionInput(t *testing.T, userID, artifactID, content string, version int64) ArtifactVersionInput {
	t.Helper()
	return ArtifactVersionInput{
		UserID: userID, SpaceID: f.space.ID, ArtifactID: artifactID, Version: version,
		Header: sealedArtifactHeader(0), UploadID: f.landedUpload(t, userID, content),
	}
}

func (f artifactsFixture) versions(t *testing.T, artifactID string) []ArtifactVersion {
	t.Helper()
	versions, err := f.database.ArtifactVersions(f.ctx, f.crew.ID, f.space.ID, artifactID)
	if err != nil {
		t.Fatalf("ArtifactVersions() error = %v", err)
	}
	return versions
}

func (f artifactsFixture) usage(t *testing.T) *SpaceStorageUsage {
	t.Helper()
	usage, err := f.database.SpaceStorageUsage(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func (f artifactsFixture) artifactEvents(t *testing.T, userID string, after int64) []SpaceEvent {
	t.Helper()
	events, _, err := f.database.SpaceEventsAfter(f.ctx, userID, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := []SpaceEvent{}
	for _, event := range events {
		if event.SpaceID == f.space.ID && (event.EventType == "artifact.changed" || event.EventType == "artifact.deleted") {
			out = append(out, event)
		}
	}
	return out
}
