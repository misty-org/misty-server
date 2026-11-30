package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	envconfig "github.com/misty-org/misty-server/internal/platform/config"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

var libraryR2Names = []string{"R2_ENDPOINT", "R2_BUCKET", "R2_ACCESS_KEY", "R2_SECRET_KEY"}

func libraryR2Configured() bool {
	for _, name := range libraryR2Names {
		if strings.TrimSpace(envconfig.Getenv(name)) != "" {
			return true
		}
	}
	return false
}

func LibraryStoreFromEnv() (api.LibraryObjectStore, error) {
	if !libraryR2Configured() {
		return diskLibraryStoreFromEnv()
	}
	for _, name := range libraryR2Names {
		if strings.TrimSpace(envconfig.Getenv(name)) == "" {
			return nil, fmt.Errorf("%s is required for Library storage", name)
		}
	}
	store, err := api.NewS3LibraryObjectStore(api.S3LibraryObjectStoreConfig{
		Endpoint: strings.TrimSpace(envconfig.Getenv("R2_ENDPOINT")), Region: "auto",
		Bucket:      strings.TrimSpace(envconfig.Getenv("R2_BUCKET")),
		AccessKeyID: strings.TrimSpace(envconfig.Getenv("R2_ACCESS_KEY")), SecretAccessKey: strings.TrimSpace(envconfig.Getenv("R2_SECRET_KEY")),
		ForcePathStyle: true, BucketPrivate: true, PermanentObjects: true,
	})
	if err != nil {
		return nil, fmt.Errorf("configure R2 Library store: %w", err)
	}
	return store, nil
}

const defaultBlobDir = "data/blobs"

func diskLibraryStoreFromEnv() (api.LibraryObjectStore, error) {
	dir := strings.TrimSpace(envconfig.Getenv("MISTY_BLOB_DIR"))
	if dir == "" {
		dir = defaultBlobDir
	}
	var key []byte
	if raw := strings.TrimSpace(envconfig.Getenv("MISTY_BLOB_SIGNING_KEY")); raw != "" {
		decoded, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(decoded) < 32 {
			return nil, errors.New("MISTY_BLOB_SIGNING_KEY must be at least 32 base64-encoded random bytes")
		}
		key = decoded
	} else if productionEnvironment() {
		return nil, errors.New("MISTY_BLOB_SIGNING_KEY is required in production when R2 is not configured")
	}
	store, err := api.NewDiskLibraryObjectStore(dir, envconfig.Getenv("MISTY_PUBLIC_API_URL"), key)
	if err != nil {
		return nil, fmt.Errorf("configure the blob folder: %w", err)
	}
	return store, nil
}
