package app

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

type irohRelay struct {
	proxy  http.Handler
	access http.Handler
}

func irohRelayURLFromEnv() (string, error) {
	raw := strings.TrimSpace(config.Getenv("IROH_RELAY_URL"))
	if raw == "" {
		return "", nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("IROH_RELAY_URL must be an absolute https URL without a query, such as https://misty.example.com/v1/relay/: %q", raw)
	}
	if !strings.HasSuffix(parsed.Path, "/") {
		parsed.Path += "/"
	}
	return parsed.String(), nil
}

func irohRelayFromEnv(database *db.Database) (*irohRelay, error) {
	public, err := irohRelayURLFromEnv()
	if err != nil || public == "" {
		return nil, err
	}
	relay := &irohRelay{}
	if token := strings.TrimSpace(config.Getenv("IROH_RELAY_ACCESS_TOKEN")); token != "" {
		relay.access = api.IrohRelayAccess(database, token)
	}
	if admin := strings.TrimSpace(config.Getenv("IROH_RELAY_ADMIN_URL")); admin != "" {
		target, err := url.Parse(admin)
		if err != nil || target.Scheme == "" || target.Host == "" {
			return nil, fmt.Errorf("IROH_RELAY_ADMIN_URL must be an absolute URL: %q", admin)
		}
		relay.proxy = prefixProxy(target, relayPath)
	}
	return relay, nil
}
