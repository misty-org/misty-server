package db

import (
	"bytes"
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
	made := f.create(t, f.owner.ID, "kept by nobody.md", content)
	retire, err := f.database.DeleteArtifact(f.ctx, f.owner.ID, f.space.ID, made.ID)
	if err != nil || len(retire) != 1 || retire[0] != made.BlobKey {
		t.Fatalf("DeleteArtifact() = %v, %v", retire, err)
	}
	return made.BlobKey
}

func TestLibArtifactWritesNeedTheWritePermission(t *testing.T) {
	f := newArtifactsFixture(t, "lib-no-write")
	made := f.create(t, f.crew.ID, "kept.md", "kept")
	f.save(t, f.crew.ID, made.ID, "kept again")
	upload := f.landedUpload(t, f.rest.ID, "pending body")
	f.libEveryoneWithout(t, spaces.PermissionArtifactsWrite)
	before := f.versions(t, made.ID)

	calls := map[string]func() error{
		"create": func() error {
			_, err := f.database.CreateArtifact(f.ctx, f.sealedInput(f.rest.ID, "x.md", upload))
			return err
		},
		"add version": func() error {
			_, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.rest.ID, SpaceID: f.space.ID, ArtifactID: made.ID,
				Version: 3, Header: sealedArtifactHeader(0), UploadID: upload})
			return err
		},
		"upload object": func() error {
			_, err := f.database.ArtifactUploadObject(f.ctx, f.rest.ID, f.space.ID, upload)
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
		"set meta": func() error {
			_, err := f.database.SetArtifactMeta(f.ctx, f.rest.ID, f.space.ID, made.ID, sealedArtifactMeta(0, "taken.md"))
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
	if got, err := f.database.Artifact(f.ctx, f.rest.ID, f.space.ID, made.ID); err != nil || !bytes.Equal(got.Meta, sealedArtifactMeta(0, "kept.md")) || got.CurrentVersion != 2 {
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
	calls := map[string]func() error{
		"add version": func() error {
			_, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.crew.ID, SpaceID: f.space.ID, ArtifactID: missing,
				Version: 2, Header: sealedArtifactHeader(0), UploadID: upload})
			return err
		},
		"set meta": func() error {
			_, err := f.database.SetArtifactMeta(f.ctx, f.crew.ID, f.space.ID, missing, sealedArtifactMeta(0, "x.md"))
			return err
		},
		"restore": func() error {
			_, err := f.database.RestoreArtifactVersion(f.ctx, f.crew.ID, f.space.ID, missing, 1)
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
	if _, err := f.database.StartArtifactUpload(f.ctx, f.crew.ID, f.space.ID, strings.ToUpper(artifactDigest("blob plan")), 9, time.Now().Add(time.Hour)); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("an upper-case digest = %v", err)
	}
	for _, bad := range []ArtifactVersionInput{
		{ArtifactID: made.ID},
		{ArtifactID: made.ID, UploadID: upload, ThreadID: "thread\x07"},
		{ArtifactID: made.ID, UploadID: upload, AgentID: "nobody-here"},
		{ArtifactID: made.ID, UploadID: upload, AgentID: strings.Repeat("a", 200)},
	} {
		bad.UserID, bad.SpaceID, bad.Version, bad.Header = f.crew.ID, f.space.ID, 2, sealedArtifactHeader(0)
		if _, err := f.database.AddArtifactVersion(f.ctx, bad); !errors.Is(err, ErrLibraryInvalid) {
			t.Fatalf("AddArtifactVersion(%+v) = %v", bad, err)
		}
	}
	for _, bad := range []ArtifactCreateInput{
		{AgentID: "agent\x01"},
		{ProjectID: strings.Repeat("p", 129)},
		{ThreadID: "a\x00b"},
	} {
		bad.UserID, bad.SpaceID, bad.ID, bad.UploadID = f.crew.ID, f.space.ID, newArtifactID(), upload
		bad.Meta, bad.Header = sealedArtifactMeta(0, "x.md"), sealedArtifactHeader(0)
		if bad.ProjectID == "" {
			bad.ProjectID = f.project
		}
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
	if _, err := f.database.AddProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID, ProjectRoleMember); err != nil {
		t.Fatal(err)
	}
	made, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.crew.ID, SpaceID: f.space.ID, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, "brief.md"), Header: sealedArtifactHeader(0), AgentID: agent.AgentID, ProjectID: project.ID, ThreadID: "thread-a", UploadID: f.landedUpload(t, f.crew.ID, "brief")})
	if err != nil || made.Artifact.AgentID != agent.AgentID || made.Artifact.ProjectID != project.ID {
		t.Fatalf("CreateArtifact() = %+v, %v", made, err)
	}
	f.create(t, f.crew.ID, "loose.md", "loose")
	next, err := f.database.AddArtifactVersion(f.ctx, ArtifactVersionInput{UserID: f.rest.ID, SpaceID: f.space.ID, ArtifactID: made.Artifact.ID,
		Version: 2, Header: sealedArtifactHeader(0), AgentID: agent.AgentID, ThreadID: "thread-b", UploadID: f.landedUpload(t, f.rest.ID, "brief two")})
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
	if _, err := f.database.CreateArtifact(f.ctx, ArtifactCreateInput{UserID: f.stranger.ID, SpaceID: other.ID, ID: newArtifactID(),
		Meta: sealedArtifactMeta(0, "x.md"), Header: sealedArtifactHeader(0), AgentID: agent.AgentID, UploadID: "upload_none"}); !errors.Is(err, ErrLibraryInvalid) {
		t.Fatalf("tagging another Space's agent = %v", err)
	}
	ids := []string{}
	for _, found := range f.libAll(t, f.crew.ID) {
		ids = append(ids, found.ID)
	}
	if !slices.Contains(ids, made.Artifact.ID) || len(ids) != 2 {
		t.Fatalf("all artifacts = %v", ids)
	}
	for _, found := range f.libAll(t, f.owner.ID) {
		if found.ID == made.Artifact.ID {
			t.Fatal("someone outside the Project sees its artifact")
		}
	}
}

func (f artifactsFixture) libAll(t *testing.T, userID string) []Artifact {
	t.Helper()
	page, err := f.database.Artifacts(f.ctx, userID, f.space.ID, ArtifactFilter{Limit: MaxArtifactPage})
	if err != nil {
		t.Fatal(err)
	}
	return page.Artifacts
}
