package db

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestLibraryExportRechecksFileAndVersionOrigins(t *testing.T) {
	f := artifactsFixture{rolesFixture: newRolesFixture(t, "export-source")}
	thread := func(space, actor string, channel *SpaceConversation) string {
		t.Helper()
		threads, err := f.database.AgentThreads(f.ctx, actor, space, channel.ID)
		if err != nil || len(threads) != 1 {
			t.Fatal(threads, err)
		}
		return threads[0].ID
	}
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.owner.ID, f.space.ID, threadAgentID, "Scout"); err != nil {
		t.Fatal(err)
	}
	g := f
	g.space = createTestSpace(t, f.database, f.ctx, f.owner.ID, "Foreign")
	if _, err := addTestSpaceAgent(f.ctx, f.database, f.owner.ID, g.space.ID, threadAgentID, "Nova"); err != nil {
		t.Fatal(err)
	}
	foreign := thread(g.space.ID, f.owner.ID, g.single(t, f.owner.ID))
	own := thread(f.space.ID, f.owner.ID, f.single(t, f.owner.ID))
	private := thread(f.space.ID, f.crew.ID, f.single(t, f.crew.ID))
	direct, _ := f.direct(t, f.crew.ID, f.rest.ID)
	owner := f.owner.ID
	for _, tc := range []struct {
		name, original, saved   string
		allowFirst, allowSecond bool
	}{
		{"private-original", private, "", false, false},
		{"private-version", "", private, true, false},
		{"missing", "missing", "", false, false},
		{"direct", direct.ID, "", false, false},
		{"foreign", foreign, "", false, false},
		{"own", own, own, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := f.input(t, owner, tc.name+".md", tc.name+" v1")
			input.ThreadID = tc.original
			input.Path = "outputs/report.md"
			written, err := f.database.CreateArtifact(f.ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			id := written.Artifact.ID
			next := f.versionInput(t, owner, id, tc.name+" v2", 2)
			next.ThreadID = tc.saved
			if _, err = f.database.AddArtifactVersion(f.ctx, next); err != nil {
				t.Fatal(err)
			}
			for index, allowed := range []bool{tc.allowFirst, tc.allowSecond} {
				version := int64(index + 1)
				if _, _, err = f.database.ArtifactContent(f.ctx, owner, f.space.ID, id, version); err != nil {
					t.Fatalf("Space browsing changed: %v", err)
				}
				in := LibraryCopy{Source: LibrarySource{Kind: "space", SpaceID: f.space.ID, ID: id, Version: version}, Destination: "personal", Nonce: uuid.NewString()}
				review, err := f.database.ReviewLibraryCopy(f.ctx, owner, in)
				if !allowed {
					if !errors.Is(err, ErrLibraryForbidden) {
						t.Fatalf("version %d export: %v", version, err)
					}
					in.Destination = f.space.ID
					if _, err = f.database.ReviewLibraryCopy(f.ctx, owner, in); !errors.Is(err, ErrLibraryForbidden) {
						t.Fatal("tag stripping via same-space copy", err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				in.Confirmation = review.Confirmation
				out, err := f.database.CommitLibraryCopy(f.ctx, owner, in, NewArtifactObjectKey(), review.SHA256)
				if err != nil || out.Path != "" || out.ThreadID != "" || out.AgentID != "" {
					t.Fatalf("copy %+v %v", out, err)
				}
				in.Source.Path = "outputs/report.md"
				if _, err = f.database.ReviewLibraryCopy(f.ctx, owner, in); !errors.Is(err, ErrLibraryInvalid) {
					t.Fatal("unexpected path allowed", err)
				}
			}
		})
	}
}

func TestLibraryExportRefusesPrivateAgentAfterReview(t *testing.T) {
	f := artifactsFixture{rolesFixture: newAgentFixture(t, "export-private")}
	steward := f.role(t, "Stewards", PermissionChannelsManage)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{steward.ID}); err != nil {
		t.Fatal(err)
	}
	a := f.create(t, f.owner.ID, "Notes.md", "open")
	next := f.versionInput(t, f.crew.ID, a.ID, "tagged", 2)
	next.AgentID = threadAgentID
	if _, err := f.database.AddArtifactVersion(f.ctx, next); err != nil {
		t.Fatal(err)
	}
	in := LibraryCopy{Source: LibrarySource{Kind: "space", SpaceID: f.space.ID, ID: a.ID, Version: 2}, Destination: "personal", Nonce: uuid.NewString()}
	preview, err := f.database.ReviewLibraryCopy(f.ctx, f.owner.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.database.SetSpaceItemVisibility(f.ctx, f.crew.ID, f.space.ID, "agent", threadAgentID, VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	in.Confirmation = preview.Confirmation
	if _, err = f.database.CommitLibraryCopy(f.ctx, f.owner.ID, in, NewArtifactObjectKey(), preview.SHA256); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatal("late private export", err)
	}
	in.Source.Version = 1
	if _, err = f.database.ReviewLibraryCopy(f.ctx, f.owner.ID, in); err != nil {
		t.Fatal("older untagged version", err)
	}
}
