package db_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestMemoryFilesLifecycleVersionsSearchAndDeparture(t *testing.T) {
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("mf_alex", "mf_alex@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	jo, err := d.CreateUserWithUsername("mf_jo", "mf_jo@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := d.CreateUserWithUsername("mf_sam", "mf_sam@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	spaceA, err := d.TestingCreateSpace(ctx, alex.ID, "Space Alpha")
	if err != nil {
		t.Fatal(err)
	}
	spaceB, err := d.TestingCreateSpace(ctx, jo.ID, "Space Beta")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := d.TestingInviteToSpace(ctx, alex.ID, spaceA.ID, jo.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.RespondToSpaceInvite(ctx, jo.ID, inv.ID, true); err != nil {
		t.Fatal(err)
	}

	// Secret rejection and 64 KiB file size rejection.
	if _, _, err := d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
		SpaceID: spaceA.ID, Path: "secrets.md", Content: "token: ghp_1234567890abcdefghij1234567890",
	}); !errors.Is(err, db.ErrMemorySecretDetected) {
		t.Fatalf("secret write err = %v, want ErrMemorySecretDetected", err)
	}
	if _, _, err := d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
		SpaceID: spaceA.ID, Path: "huge.md", Content: strings.Repeat("x", db.MaxMemoryFileBytes+1),
	}); !errors.Is(err, db.ErrMemoryFileTooLarge) {
		t.Fatalf("oversize write err = %v, want ErrMemoryFileTooLarge", err)
	}

	// Create starts private; website origin persists across edits until checked.
	f, created, err := d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
		SpaceID: spaceA.ID, Path: "docs/release.md", Content: "Release color is cerulean blue", Origin: "website", SourceDetail: "https://example.test/spec",
	})
	if err != nil || !created || f.IsPublic || f.Version != 1 || f.Origin != "website" {
		t.Fatalf("create file = (%+v, %v, %v)", f, created, err)
	}

	// Teammate Alex cannot see Jo's private file; outsider cannot see anything.
	alexFiles, err := d.ListMemoryFiles(ctx, alex.ID, db.ListMemoryFilesFilter{SpaceID: spaceA.ID})
	if err != nil || len(alexFiles) != 0 {
		t.Fatalf("Alex saw private file: %+v (%v)", alexFiles, err)
	}
	if _, err := d.GetMemoryFile(ctx, outsider.ID, f.ID); !errors.Is(err, db.ErrMemoryNotFound) {
		t.Fatalf("outsider GetMemoryFile = %v, want ErrMemoryNotFound", err)
	}

	// Optimistic concurrency rejects stale expected_version and returns current file.
	if conflict, _, err := d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
		FileID: f.ID, Path: f.Path, Content: "stale", ExpectedVersion: 99,
	}); !errors.Is(err, db.ErrMemoryConflict) || conflict == nil || conflict.Version != 1 {
		t.Fatalf("stale write = (%+v, %v), want ErrMemoryConflict", conflict, err)
	}

	// Edit preserves origin='website'; CheckMemoryFile marks exact version checked.
	f, _, err = d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
		FileID: f.ID, Path: f.Path, Content: "Release color is cerulean cobalt", ExpectedVersion: 1, Origin: "you",
	})
	if err != nil || f.Version != 2 || f.Origin != "website" || f.IsChecked {
		t.Fatalf("edit unchecked website file = (%+v, %v)", f, err)
	}
	f, err = d.CheckMemoryFile(ctx, jo.ID, f.ID, 2)
	if err != nil || !f.IsChecked || f.CheckedVersion != 2 {
		t.Fatalf("CheckMemoryFile = (%+v, %v)", f, err)
	}

	// Owner publishes file (version-pinned); Alex can now read & FTS-search it with snippet.
	f, err = d.SetMemoryFilePublic(ctx, jo.ID, f.ID, 2, true)
	if err != nil || !f.IsPublic || f.Version != 3 {
		t.Fatalf("SetMemoryFilePublic = (%+v, %v)", f, err)
	}
	hits, err := d.SearchMemoryFiles(ctx, alex.ID, "cobalt", spaceA.ID, true, 10)
	if err != nil || len(hits) != 1 || hits[0].ID != f.ID || !strings.Contains(strings.ToLower(hits[0].Snippet), "cobalt") {
		t.Fatalf("Alex SearchMemoryFiles = (%+v, %v)", hits, err)
	}

	// Space owner Alex can switch Jo's public file back to private, but CANNOT publish it.
	f, err = d.SetMemoryFilePublic(ctx, alex.ID, f.ID, f.Version, false)
	if err != nil || f.IsPublic {
		t.Fatalf("Space owner unpublish = (%+v, %v)", f, err)
	}
	if _, err := d.SetMemoryFilePublic(ctx, alex.ID, f.ID, f.Version, true); !errors.Is(err, db.ErrSpaceForbidden) {
		t.Fatalf("Space owner republish err = %v, want ErrSpaceForbidden", err)
	}

	// Re-publish as owner Jo, then test 20-version retention pruning.
	f, err = d.SetMemoryFilePublic(ctx, jo.ID, f.ID, f.Version, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 23; i++ {
		f, _, err = d.WriteMemoryFile(ctx, jo.ID, db.WriteMemoryFileInput{
			FileID: f.ID, Path: f.Path, Content: fmt.Sprintf("Iteration %d cobalt notes", i), ExpectedVersion: f.Version,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	versions, err := d.ListMemoryFileVersions(ctx, jo.ID, f.ID)
	if err != nil || len(versions) != db.MaxMemoryVersionsRetained {
		t.Fatalf("retained versions = %d (%v), want %d", len(versions), err, db.MaxMemoryVersionsRetained)
	}

	// Trash & Restore ALWAYS restores as private.
	f, err = d.TrashMemoryFile(ctx, jo.ID, f.ID, f.Version)
	if err != nil || f.TrashedAt == nil || f.IsPublic {
		t.Fatalf("TrashMemoryFile = (%+v, %v)", f, err)
	}
	f, err = d.RestoreMemoryFile(ctx, jo.ID, f.ID, f.Version)
	if err != nil || f.TrashedAt != nil || f.IsPublic {
		t.Fatalf("RestoreMemoryFile = (%+v, %v)", f, err)
	}

	// Publish again, then remove Jo from Space A: file becomes departed & private immediately,
	// and Jo can move it to Space B where it arrives private.
	f, err = d.SetMemoryFilePublic(ctx, jo.ID, f.ID, f.Version, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RemoveSpaceMember(ctx, alex.ID, spaceA.ID, jo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetMemoryFile(ctx, alex.ID, f.ID); !errors.Is(err, db.ErrMemoryNotFound) {
		t.Fatalf("Alex still sees departed member's file: %v", err)
	}
	departed, err := d.ListMemoryFiles(ctx, jo.ID, db.ListMemoryFilesFilter{OnlyDeparted: true})
	if err != nil || len(departed) != 1 || departed[0].DepartedAt == nil || departed[0].IsPublic {
		t.Fatalf("Jo departed files = (%+v, %v)", departed, err)
	}
	moved, err := d.MoveMemoryFile(ctx, jo.ID, f.ID, spaceB.ID, "rescued/release.md", departed[0].Version)
	if err != nil || moved.IsPublic || moved.DepartedAt != nil || *moved.SpaceID != spaceB.ID {
		t.Fatalf("MoveMemoryFile departed -> Space B = (%+v, %v)", moved, err)
	}

	// Account export includes Jo's own memory file and never teammates' files.
	if _, _, err := d.WriteMemoryFile(ctx, alex.ID, db.WriteMemoryFileInput{
		SpaceID: spaceA.ID, Path: "alex-private.md", Content: "Alex secret note",
	}); err != nil {
		t.Fatal(err)
	}
	exp, err := d.AccountPortableExport(ctx, jo.ID)
	if err != nil || len(exp.MemoryFiles) != 1 || exp.MemoryFiles[0].ID != moved.ID {
		t.Fatalf("AccountPortableExport memory_files = (%+v, %v)", exp.MemoryFiles, err)
	}

	// Space member limit is capped at 50.
	for i := 0; i < 49; i++ {
		m, err := d.CreateUserWithUsername(fmt.Sprintf("cap_%d", i), fmt.Sprintf("cap_%d@example.com", i), "password123")
		if err != nil {
			t.Fatal(err)
		}
		inv, err := d.TestingInviteToSpace(ctx, alex.ID, spaceA.ID, m.Email)
		if err != nil {
			t.Fatalf("invite #%d failed: %v", i+2, err)
		}
		if _, err := d.RespondToSpaceInvite(ctx, m.ID, inv.ID, true); err != nil {
			t.Fatalf("accept #%d failed: %v", i+2, err)
		}
	}
	fiftyFirst, err := d.CreateUserWithUsername("cap_51", "cap_51@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.TestingInviteToSpace(ctx, alex.ID, spaceA.ID, fiftyFirst.Email); !errors.Is(err, db.ErrSpacePeopleLimit) {
		t.Fatalf("51st member invite err = %v, want ErrSpacePeopleLimit", err)
	}
}
