package api

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestValidateSpaceExtensionBundle(t *testing.T) {
	validCommit := strings.Repeat("a", 40)
	validHash := strings.Repeat("b", 64)

	valid := []db.SpaceExtensionBundleItem{
		{
			Source:      "catalog",
			ID:          "stablyai.tokyo-night",
			Version:     "1.2.0",
			Commit:      validCommit,
			ContentHash: validHash,
			Reason:      "Shared Space theme",
		},
		{
			Source:      "git",
			ID:          "acme.pr-radar",
			Version:     "0.4.1",
			Commit:      validCommit,
			ContentHash: validHash,
			Reason:      "PR status in Studio",
		},
	}
	out, err := db.ValidateSpaceExtensionBundle(valid)
	if err != nil {
		t.Fatalf("expected valid bundle, got err=%v", err)
	}
	if len(out) != 2 {
		t.Fatalf("len(out) = %d, want 2", len(out))
	}

	// Reject local source (unpinned)
	if _, err := db.ValidateSpaceExtensionBundle([]db.SpaceExtensionBundleItem{{
		Source: "local", ID: "demo", Version: "1.0.0", Commit: validCommit, ContentHash: validHash,
	}}); err == nil {
		t.Fatalf("expected local source to be rejected")
	}

	// Reject unpinned commit or hash
	if _, err := db.ValidateSpaceExtensionBundle([]db.SpaceExtensionBundleItem{{
		Source: "catalog", ID: "demo", Version: "1.0.0", Commit: "main", ContentHash: validHash,
	}}); err == nil {
		t.Fatalf("expected non-40-hex commit to be rejected")
	}
	if _, err := db.ValidateSpaceExtensionBundle([]db.SpaceExtensionBundleItem{{
		Source: "catalog", ID: "demo", Version: "1.0.0", Commit: validCommit, ContentHash: "short",
	}}); err == nil {
		t.Fatalf("expected non-64-hex contentHash to be rejected")
	}

	// Reject duplicates
	if _, err := db.ValidateSpaceExtensionBundle([]db.SpaceExtensionBundleItem{
		{Source: "catalog", ID: "dup", Version: "1.0.0", Commit: validCommit, ContentHash: validHash},
		{Source: "catalog", ID: "dup", Version: "1.0.1", Commit: validCommit, ContentHash: validHash},
	}); err == nil {
		t.Fatalf("expected duplicate source:id to be rejected")
	}
}
