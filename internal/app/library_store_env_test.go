package app

import (
	"encoding/base64"
	"strings"
	"testing"
)

func clearLibraryEnv(t *testing.T) {
	t.Helper()
	for _, name := range append(libraryR2Names, "MISTY_BLOB_DIR", "MISTY_BLOB_SIGNING_KEY", "MISTY_ENVIRONMENT") {
		t.Setenv(name, "")
	}
}

func TestR2IsUsedOnlyWhenEveryOneOfItsSettingsIsGiven(t *testing.T) {
	clearLibraryEnv(t)
	t.Setenv("R2_ENDPOINT", "https://account.r2.cloudflarestorage.com")
	t.Setenv("R2_BUCKET", "misty")
	if _, err := LibraryStoreFromEnv(); err == nil || !strings.Contains(err.Error(), "R2_ACCESS_KEY") {
		t.Fatalf("a half-configured R2 gave %v", err)
	}
	t.Setenv("R2_ACCESS_KEY", "access")
	t.Setenv("R2_SECRET_KEY", "secret")
	if store, err := LibraryStoreFromEnv(); err != nil || store == nil {
		t.Fatalf("a configured R2 gave %v %v", store, err)
	}
}

func TestTheBlobFolderNeedsAStrongSigningKeyInProduction(t *testing.T) {
	clearLibraryEnv(t)
	t.Setenv("MISTY_BLOB_DIR", t.TempDir())
	t.Setenv("MISTY_BLOB_SIGNING_KEY", base64.StdEncoding.EncodeToString([]byte("short")))
	if _, err := LibraryStoreFromEnv(); err == nil {
		t.Fatal("a short blob signing key was taken")
	}
	t.Setenv("MISTY_BLOB_SIGNING_KEY", "not base64!")
	if _, err := LibraryStoreFromEnv(); err == nil {
		t.Fatal("a blob signing key that isn't base64 was taken")
	}
	t.Setenv("MISTY_BLOB_SIGNING_KEY", "")
	t.Setenv("MISTY_ENVIRONMENT", "production")
	if _, err := LibraryStoreFromEnv(); err == nil {
		t.Fatal("production ran the blob folder with no signing key")
	}
	t.Setenv("MISTY_BLOB_SIGNING_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if store, err := LibraryStoreFromEnv(); err != nil || store == nil {
		t.Fatalf("a keyed blob folder gave %v %v", store, err)
	}
	t.Setenv("MISTY_ENVIRONMENT", "")
	t.Setenv("MISTY_BLOB_SIGNING_KEY", "")
	if store, err := LibraryStoreFromEnv(); err != nil || store == nil {
		t.Fatalf("a development blob folder gave %v %v", store, err)
	}
}
