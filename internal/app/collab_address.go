package app

import (
	"net/url"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
)

func publicAPIOrigin() string {
	parsed, err := url.Parse(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func CollabURL() string {
	return publicAPIOrigin()
}
