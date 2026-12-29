package api

import (
	"net/http"
	"strings"
	"time"
)

func (l *APIRateLimiter) limiterFor(method, path string, policy RateLimitPolicy) *SlidingWindowLimiter {
	key := method + " " + path

	l.Mu.Lock()
	defer l.Mu.Unlock()

	limiter, ok := l.Limiters[key]
	if ok {
		return limiter
	}
	_, explicit := l.RoutePolicies[key]
	if !explicit && len(l.Limiters) >= MaxTrackedRoutes {
		key = method + " " + overflowRouteKey
		if overflow, exists := l.Limiters[key]; exists {
			return overflow
		}
	}
	limiter = NewSlidingWindowLimiter(policy.Limit, policy.Window)
	l.Limiters[key] = limiter
	return limiter
}

const overflowRouteKey = "{overflow}"

var costBearingRoutes = map[string]bool{
	"/spaces/{spaceID}/attachments/{id}/download": true,
}

// computerRequestLimit is for each address, with room for a few people there. What one person may ask is limited in
// hostControl.allowRequest.
const (
	computerRequestRoute = "POST /me/computers/{id}/requests"
	computerRequestLimit = 3000
)

// isComputerRequest tells whether only computerRequestLimit counts a request. A phone's Work screens and a file sent
// to an agent make many, and they must neither use up the total for all requests nor get everyone at the address
// blocked.
func isComputerRequest(r *http.Request) bool {
	return r.Method+" "+NormalizeRateLimitPath(r.URL.Path) == computerRequestRoute
}

func NormalizeRateLimitPath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "/"
	}
	if trimmed == "/v1" {
		return "/"
	}
	if strings.HasPrefix(trimmed, "/v1/") {
		trimmed = trimmed[len("/v1"):]
	}
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if parts[0] == "spaces" && len(parts) >= 2 {
		parts[1] = "{spaceID}"
		for index := 2; index < len(parts); index++ {
			if looksLikeRatePathIdentifier(parts[index]) {
				parts[index] = "{id}"
			}
		}
		return "/" + strings.Join(parts, "/")
	}
	if parts[0] == "me" && len(parts) == 4 && parts[1] == "computers" && parts[3] == "requests" {
		return "/me/computers/{id}/requests"
	}
	if parts[0] == "me" {
		// One limiter for each kind of request, not for each thing it is about.
		for index := 2; index < len(parts); index++ {
			if looksLikeRatePathIdentifier(parts[index]) {
				parts[index] = "{id}"
			}
		}
		return "/" + strings.Join(parts, "/")
	}
	if parts[0] == "people" && len(parts) >= 2 {
		parts[1] = "{userID}"
		return "/" + strings.Join(parts, "/")
	}
	if parts[0] == "invites" && len(parts) == 2 {
		return "/invites/{code}"
	}
	if parts[0] == "operator" && len(parts) >= 4 && (parts[2] == "accounts" || parts[2] == "reports") {
		parts[3] = "{id}"
		return "/" + strings.Join(parts, "/")
	}
	return trimmed
}

func looksLikeRatePathIdentifier(segment string) bool {
	if len(segment) < 16 {
		return false
	}
	if strings.ContainsAny(segment, "_-") {
		return true
	}
	for _, character := range segment {
		isHex := (character >= '0' && character <= '9') ||
			(character >= 'a' && character <= 'f') ||
			(character >= 'A' && character <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func retryAfterSeconds(duration time.Duration) int {
	if duration <= 0 {
		return 1
	}
	seconds := int(duration / time.Second)
	if duration%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		return 1
	}
	return seconds
}
