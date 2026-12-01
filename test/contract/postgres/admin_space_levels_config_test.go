package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAdminSpaceLevelsRefuseConfigsThatCannotWork(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":                 `{"thresholds":`,
		"a level short":            `{"thresholds":[2,4],"levels":[{},{}]}`,
		"a threshold at zero":      `{"thresholds":[0],"levels":[{},{}]}`,
		"thresholds falling":       `{"thresholds":[4,2],"levels":[{},{},{}]}`,
		"negative storage a boost": `{"thresholds":[2],"storage_bytes_per_boost":-1,"levels":[{},{}]}`,
		"history of no days":       `{"thresholds":[2],"levels":[{"history_days":0},{}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MISTY_SPACE_LEVELS", raw)
			if levels, err := SpaceLevelsConfigured(); err == nil {
				t.Fatalf("SpaceLevelsConfigured() = %+v, want an error", levels)
			}
			if _, err := SpaceLevelsConfigured(); err == nil {
				t.Fatal("the second read forgot the config was broken")
			}
		})
	}
	t.Setenv("MISTY_SPACE_LEVELS", `{"thresholds":[2],"levels":[{"history_days":7},{"history_days":null}]}`)
	if levels, err := SpaceLevelsConfigured(); err != nil || len(levels.Levels) != 2 {
		t.Fatalf("a sound config = %+v, %v", levels, err)
	}
}

func adminUpload(ctx context.Context, database *Database, userID, spaceID string, size int64) error {
	key := uuid.NewString()
	_, err := database.CreateLibraryUpload(ctx, userID, spaceID, UploadPurposeChatAttachment, "f.bin", "application/octet-stream", size,
		strings.Repeat("b", 64), "objects/"+key, "token-"+key, time.Now().Add(time.Hour))
	return err
}

func TestAdminTheTopLevelCanLeaveAStoragesSizeOpen(t *testing.T) {
	t.Setenv("MISTY_SPACE_LEVELS", `{"thresholds":[1,2],"levels":[{},{"storage_bytes":100},{"storage_bytes":null}]}`)
	database := openTestDatabase(t)
	ctx := context.Background()
	owner, err := database.CreateUser("admin-open-storage@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space := createTestSpace(t, database, ctx, owner.ID, "Open storage")
	if err := database.SetSpaceBoosts(ctx, space.ID, owner.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := adminUpload(ctx, database, owner.ID, space.ID, 1000); !errors.Is(err, ErrSpaceStorageLimit) {
		t.Fatalf("1000 bytes at level 1 = %v, want ErrSpaceStorageLimit", err)
	}
	if err := database.SetSpaceBoosts(ctx, space.ID, owner.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := adminUpload(ctx, database, owner.ID, space.ID, 1_000_000); err != nil {
		t.Fatalf("a large file at the open top level = %v", err)
	}
}

func TestAdminBoostedSpacesKeepTheirFilesOffTheUploadersOwnStorage(t *testing.T) {
	t.Setenv("MISTY_SPACE_LEVELS", `{"thresholds":[1],"levels":[{},{"storage_bytes":100000}]}`)
	database := openTestDatabase(t)
	ctx := context.Background()
	owner, err := database.CreateUser("admin-boosted-storage@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	boosted := createTestSpace(t, database, ctx, owner.ID, "Boosted")
	plain := createTestSpace(t, database, ctx, owner.ID, "Plain")
	if err := database.SetAccountLimits(ctx, owner.ID, AccountLimits{StorageBytes: limit(1000)}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetSpaceBoosts(ctx, boosted.ID, owner.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := adminUpload(ctx, database, owner.ID, boosted.ID, 900); err != nil {
		t.Fatalf("900 bytes in the boosted Space = %v", err)
	}
	if err := adminUpload(ctx, database, owner.ID, plain.ID, 500); err != nil {
		t.Fatalf("500 bytes elsewhere after 900 in the boosted Space = %v", err)
	}
	if err := adminUpload(ctx, database, owner.ID, plain.ID, 600); !errors.Is(err, ErrLibraryQuota) {
		t.Fatalf("1100 bytes of the person's own = %v, want ErrLibraryQuota", err)
	}
}
