package app

import (
	"net/url"
	"strconv"
	"strings"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func AllowedCORSOrigins() []string {
	origins := []string{
		"tauri://localhost",
		"http://tauri.localhost",
		"https://tauri.localhost",
		"https://mistysys.com",
	}
	if !productionEnvironment() {
		origins = append(origins, "http://localhost:5173", "http://127.0.0.1:5173", "http://localhost:5174", "http://127.0.0.1:5174")
	}
	return origins
}

var allowedCORSRequestHeaders = []string{
	"Accept",
	"Authorization",
	"Content-Type",
	"Idempotency-Key",
	"X-Request-ID",
	"X-Misty-Platform",
	"X-Misty-App-Version",
	"X-Misty-CSRF",
	"X-Misty-Release-Channel",
	"X-Misty-Library-Upload-Token",
	"X-Misty-Filename",
	"X-Misty-Mime",
	"If-Match",
	"X-Misty-Device",
	"X-Misty-Device-Name",
	"DPoP",
	api.RunApprovalHeader,
}

func IsAllowedCORSOrigin(origin string) bool {
	for _, allowed := range AllowedCORSOrigins() {
		if strings.EqualFold(origin, allowed) {
			return true
		}
	}
	if productionEnvironment() {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "http" || !IsLocalhostHostname(parsed.Hostname()) || parsed.Path != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	port, err := strconv.Atoi(parsed.Port())
	return err == nil && port >= 5173 && port <= 5222
}
