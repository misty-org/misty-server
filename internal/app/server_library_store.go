package app

import (
	"fmt"
	"strings"

	envconfig "github.com/misty-org/misty-server/internal/platform/config"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func LibraryStoreFromEnv() (api.LibraryObjectStore, error) {
	for _, name := range []string{"R2_ENDPOINT", "R2_BUCKET", "R2_ACCESS_KEY", "R2_SECRET_KEY"} {
		if strings.TrimSpace(envconfig.Getenv(name)) == "" {
			return nil, fmt.Errorf("%s is required: %s", name, inStack)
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
