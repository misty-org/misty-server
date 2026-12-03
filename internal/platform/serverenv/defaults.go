package serverenv

import (
	"fmt"
	"strings"
)

type Names struct {
	Tunnel, LibraryBucket, BackupBucket, LibraryToken, BackupToken string
}

func ResourceNames(hostname string) Names {
	slug := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(hostname)), ".", "-")
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	base := "misty-" + slug
	return Names{
		Tunnel:        base,
		LibraryBucket: "misty-space-drive",
		BackupBucket:  "misty-db-backups",
		LibraryToken:  "misty space drive",
		BackupToken:   "misty db backups",
	}
}

const LiveKitAPIKey = "misty"

func LiveKitURL(hostname string) string {
	return "wss://" + strings.ToLower(strings.TrimSpace(hostname)) + "/v1/calls"
}

func PublicAPIURL(hostname string) string {
	return "https://" + strings.ToLower(strings.TrimSpace(hostname)) + "/v1"
}

func Defaults(getenv func(string) string) (map[string]string, error) {
	values := map[string]string{}
	unset := func(name string) bool { return strings.TrimSpace(getenv(name)) == "" }
	if encoded := strings.TrimSpace(getenv(APISecretName)); encoded != "" {
		secret, err := DecodeSecret(APISecretName, encoded)
		if err != nil {
			return nil, err
		}
		versions, err := ParseVersions(getenv(VersionsName))
		if err != nil {
			return nil, err
		}
		for _, key := range Keys {
			if key.Scope != FromAPISecret {
				continue
			}
			version := versions.Of(key.Purpose)
			if unset(key.Name) {
				if values[key.Name], err = key.Value(secret, version.Current); err != nil {
					return nil, fmt.Errorf("%s: %w", key.Name, err)
				}
			}
			if key.Previous != "" && version.Previous > 0 && unset(key.Previous) {
				if values[key.Previous], err = key.PreviousValue(secret, version.Previous); err != nil {
					return nil, fmt.Errorf("%s: %w", key.Previous, err)
				}
			}
		}
		values["LIVEKIT_API_KEY"] = LiveKitAPIKey
	}
	hostname := strings.TrimSpace(getenv("MISTY_HOSTNAME"))
	if hostname != "" && strings.TrimSpace(getenv("MISTY_ENVIRONMENT")) == "production" {
		values["MISTY_PUBLIC_API_URL"] = PublicAPIURL(hostname)
		values["R2_BUCKET"] = ResourceNames(hostname).LibraryBucket
		values["LIVEKIT_URL"] = LiveKitURL(hostname)
	}
	return values, nil
}
