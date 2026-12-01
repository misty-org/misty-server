package db

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (f artifactsFixture) libEveryoneWithout(t *testing.T, permission string) {
	t.Helper()
	everyone := f.everyone(t)
	kept := []string{}
	for _, held := range everyone.Permissions {
		if held != permission {
			kept = append(kept, held)
		}
	}
	if _, err := f.database.UpdateSpaceRole(f.ctx, f.owner.ID, f.space.ID, everyone.ID, SpaceRoleInput{Permissions: &kept}); err != nil {
		t.Fatalf("UpdateSpaceRole(everyone) error = %v", err)
	}
}

func (f artifactsFixture) libBlob(t *testing.T, content string) string {
	t.Helper()
	key, err := f.database.EnsureArtifactBlob(f.ctx, f.space.ID, NewArtifactObjectKey(), artifactDigest(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestLibArtifactWritesNeedTheWritePermission(t *testing.T) {
	f := newArtifactsFixture(t, "lib-no-write")
	made := f.create(t, f.crew.ID, "kept.md", "kept")
	f.save(t, f.crew.ID, made.ID, "kept again")
	upload := f.landedUpload(t, f.rest.ID, "pending body")
	key := f.libBlob(t, "server body")
	f.libEveryoneWithout(t, spaces.PermissionArtifactsWrite)
	before := f.versions(t, made.ID)

	calls := map[string]func() error{
		"create": func() error {
			_, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "x.md", UploadID: upload})
			return err
		},
		"create from blob": func() error {
			_, err := f.database.CreateArtifactFromBlob(f.ctx, ArtifactCreateInput{UserID: f.rest.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "x.md"}, key, artifactDigest("server body"), int64(len("server body")))
			return err
		},
		"add version": func() error {
			_, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.rest.ID, SpaceID: f.space.ID, ArtifactID: made.ID, UploadID: upload})
			return err
		},
		"save blob": func() error {
			_, _, err := f.database.SaveArtifactBlob(f.ctx, f.rest.ID, f.space.ID, made.ID, key, artifactDigest("server body"), int64(len("server body")), 0, false)
			return err
		},
		"start upload": func() error {
			_, err := f.database.StartArtifactUpload(f.ctx, f.rest.ID, f.space.ID, artifactDigest("y"), 1, time.Now().Add(time.Hour))
			return err
		},
		"read upload": func() error {
			_, err := f.database.ArtifactUploadByID(f.ctx, f.rest.ID, f.space.ID, upload)
			return err
		},
		"rename": func() error {
			_, err := f.database.RenameArtifact(f.ctx, f.rest.ID, f.space.ID, made.ID, "taken.md")
			return err
		},
		"restore": func() error {
			_, err := f.database.RestoreArtifactVersion(f.ctx, f.rest.ID, f.space.ID, made.ID, 1)
			return err
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrLibraryForbidden) {
			t.Fatalf("%s without artifacts.write = %v, want ErrLibraryForbidden", name, err)
		}
	}
	after := f.versions(t, made.ID)
	if len(after) != len(before) || after[0].Version != before[0].Version {
		t.Fatalf("versions changed: %+v -> %+v", before, after)
	}
	if got, err := f.database.Artifact(f.ctx, f.rest.ID, f.space.ID, made.ID); err != nil || got.Name != "kept.md" || got.CurrentVersion != 2 {
		t.Fatalf("a member without write rights still reads = %+v, %v", got, err)
	}
	if page, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, ArtifactFilter{}); err != nil || len(page.Artifacts) != 1 {
		t.Fatalf("listing without write rights = %+v, %v", page, err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.crew.ID, f.space.ID, made.ID); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatalf("the maker without write rights deleted their artifact: %v", err)
	}
}

func TestLibArtifactManagersRemoveOthersWork(t *testing.T) {
	f := newArtifactsFixture(t, "lib-manage")
	made := f.create(t, f.crew.ID, "crew.md", "one")
	f.save(t, f.crew.ID, made.ID, "two")
	f.save(t, f.crew.ID, made.ID, "three")
	manager := f.role(t, "Curators", spaces.PermissionArtifactsManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.rest.ID, []string{manager.ID}); err != nil {
		t.Fatal(err)
	}
	retire, err := f.database.DeleteArtifactVersion(f.ctx, f.rest.ID, f.space.ID, made.ID, 1)
	if err != nil || len(retire) != 1 {
		t.Fatalf("a manager trimming a version = %v, %v", retire, err)
	}
	cleared, err := f.database.ClearArtifactVersions(f.ctx, f.rest.ID, f.space.ID, made.ID)
	if err != nil || cleared.Artifact.VersionCount != 1 || cleared.Artifact.CurrentVersion != 3 {
		t.Fatalf("a manager clearing history = %+v, %v", cleared, err)
	}
	if _, err := f.database.DeleteArtifact(f.ctx, f.rest.ID, f.space.ID, made.ID); err != nil {
		t.Fatalf("a manager deleting another's artifact = %v", err)
	}
	if page, err := f.database.Artifacts(f.ctx, f.crew.ID, f.space.ID, ArtifactFilter{}); err != nil || len(page.Artifacts) != 0 {
		t.Fatalf("after the manager's delete = %+v, %v", page, err)
	}
}

func TestLibArtifactCallsOnMissingArtifactsSayNotFound(t *testing.T) {
	f := newArtifactsFixture(t, "lib-missing")
	missing := newArtifactID()
	upload := f.landedUpload(t, f.crew.ID, "body")
	key := f.libBlob(t, "blob body")
	digest, size := artifactDigest("blob body"), int64(len("blob body"))
	calls := map[string]func() error{
		"add version": func() error {
			_, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.crew.ID, SpaceID: f.space.ID, ArtifactID: missing, UploadID: upload})
			return err
		},
		"save blob": func() error {
			_, _, err := f.database.SaveArtifactBlob(f.ctx, f.crew.ID, f.space.ID, missing, key, digest, size, 0, false)
			return err
		},
		"rename": func() error {
			_, err := f.database.RenameArtifact(f.ctx, f.crew.ID, f.space.ID, missing, "x.md")
			return err
		},
		"delete version": func() error {
			_, err := f.database.DeleteArtifactVersion(f.ctx, f.crew.ID, f.space.ID, missing, 1)
			return err
		},
		"clear": func() error {
			_, err := f.database.ClearArtifactVersions(f.ctx, f.crew.ID, f.space.ID, missing)
			return err
		},
		"versions": func() error {
			_, err := f.database.ArtifactVersions(f.ctx, f.crew.ID, f.space.ID, missing)
			return err
		},
		"content": func() error {
			_, _, err := f.database.ArtifactContent(f.ctx, f.crew.ID, f.space.ID, missing, 0)
			return err
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("%s on a missing artifact = %v, want ErrArtifactNotFound", name, err)
		}
	}
	if got := f.usage(t); got.SpaceUsedBytes != 0 {
		t.Fatalf("storage used after refused calls = %d", got.SpaceUsedBytes)
	}
}

func TestLibArtifactInputsAreValidatedBeforeWriting(t *testing.T) {
	f := newArtifactsFixture(t, "lib-inputs")
	made := f.create(t, f.crew.ID, "plan.md", "plan")
	upload := f.landedUpload(t, f.crew.ID, "next plan")
	key := f.libBlob(t, "blob plan")
	upper := strings.ToUpper(artifactDigest("blob plan"))
	if _, err := f.database.CreateArtifactFromBlob(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "x.md"}, key, upper, 9); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an upper-case digest = %v", err)
	}
	if _, _, err := f.database.SaveArtifactBlob(f.ctx, f.crew.ID, f.space.ID, made.ID, key, artifactDigest("blob plan"), 0, made.Revision, true); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an empty blob save = %v", err)
	}
	if _, _, err := f.database.SaveArtifactBlob(f.ctx, f.crew.ID, f.space.ID, made.ID, NewArtifactObjectKey(), artifactDigest("never stored"), 12, made.Revision, true); !errors.Is(err, ErrArtifactBlobMissing) {
		t.Fatalf("saving a blob that isn't stored = %v", err)
	}
	for _, bad := range []ArtifactVersionInput{
		{ArtifactID: made.ID},
		{ArtifactID: made.ID, UploadID: upload, ThreadID: "thread\x07"},
		{ArtifactID: made.ID, UploadID: upload, AgentID: "nobody-here"},
		{ArtifactID: made.ID, UploadID: upload, AgentID: strings.Repeat("a", 200)},
	} {
		bad.UserID, bad.SpaceID = f.crew.ID, f.space.ID
		if _, err := f.database.AddArtifactVersion(f.ctx, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("AddArtifactVersion(%+v) = %v", bad, err)
		}
	}
	for _, bad := range []ArtifactCreateInput{
		{Name: "x.md", AgentID: "agent\x01"},
		{Name: "x.md", ProjectID: strings.Repeat("p", 129)},
		{Name: "x.md", Path: "a\x00b"},
	} {
		bad.UserID, bad.SpaceID, bad.ID, bad.UploadID = f.crew.ID, f.space.ID, newArtifactID(), upload
		if _, err := f.database.CreateArtifact(f.ctx, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("CreateArtifact(%+v) = %v", bad, err)
		}
	}
	if got := f.versions(t, made.ID); len(got) != 1 {
		t.Fatalf("refused saves left versions: %+v", got)
	}
	badTime := base64.RawURLEncoding.EncodeToString([]byte("yesterday|" + made.ID))
	if _, err := f.database.Artifacts(f.ctx, f.crew.ID, f.space.ID, ArtifactFilter{Cursor: badTime}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("a cursor with no time = %v", err)
	}
	if message := (ArtifactStaleError{Revision: 7}).Error(); !strings.Contains(message, "7") {
		t.Fatalf("stale error = %q, want the revision", message)
	}
}

func TestLibArtifactsKeepTheAgentAndProjectThatMadeThem(t *testing.T) {
	f := newArtifactsFixture(t, "lib-tags")
	agent, err := addTestSpaceAgent(f.ctx, f.database, f.crew.ID, f.space.ID, "agent-lib-writer", "Writer")
	if err != nil {
		t.Fatal(err)
	}
	name := "Launch"
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	made, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(), Name: "brief.md",
		AgentID: agent.AgentID, ProjectID: project.ID, ThreadID: "thread-a", UploadID: f.landedUpload(t, f.crew.ID, "brief")})
	if err != nil || made.Artifact.AgentID != agent.AgentID || made.Artifact.ProjectID != project.ID {
		t.Fatalf("CreateArtifact() = %+v, %v", made, err)
	}
	f.create(t, f.crew.ID, "loose.md", "loose")
	next, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.rest.ID, SpaceID: f.space.ID, ArtifactID: made.Artifact.ID,
		AgentID: agent.AgentID, ThreadID: "thread-b", UploadID: f.landedUpload(t, f.rest.ID, "brief two")})
	if err != nil || next.Artifact.CurrentVersion != 2 {
		t.Fatalf("AddArtifactVersion() = %+v, %v", next, err)
	}
	if versions := f.versions(t, made.Artifact.ID); versions[0].SavedByAgentID != agent.AgentID || versions[0].SavedByUserID != f.rest.ID {
		t.Fatalf("newest version = %+v", versions[0])
	}
	for _, filter := range []ArtifactFilter{{AgentID: agent.AgentID}, {ProjectID: project.ID}} {
		page, err := f.database.Artifacts(f.ctx, f.rest.ID, f.space.ID, filter)
		if err != nil || len(page.Artifacts) != 1 || page.Artifacts[0].ID != made.Artifact.ID {
			t.Fatalf("Artifacts(%+v) = %+v, %v", filter, page, err)
		}
	}
	other := createTestSpace(t, f.database, f.ctx, f.stranger.ID, "Elsewhere")
	if _, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.stranger.ID, SpaceID: other.ID, ID: newArtifactID(), Name: "x.md",
		AgentID: agent.AgentID, UploadID: "upload_none"}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("tagging another Space's agent = %v", err)
	}
	ids := []string{}
	for _, found := range f.libAll(t) {
		ids = append(ids, found.ID)
	}
	if !slices.Contains(ids, made.Artifact.ID) || len(ids) != 2 {
		t.Fatalf("all artifacts = %v", ids)
	}
}

func (f artifactsFixture) libAll(t *testing.T) []Artifact {
	t.Helper()
	page, err := f.database.Artifacts(f.ctx, f.owner.ID, f.space.ID, ArtifactFilter{Limit: MaxArtifactPage})
	if err != nil {
		t.Fatal(err)
	}
	return page.Artifacts
}
