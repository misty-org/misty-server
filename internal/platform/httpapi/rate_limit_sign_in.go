package api

import (
	"strings"
	"time"
)

var signInRoutePolicies = map[string]RateLimitPolicy{
	"POST /auth/device":                   {Limit: 10, Window: time.Minute},
	"GET /auth/device/{id}":               {Limit: 60, Window: time.Minute},
	"GET /auth/device/lookup":             {Limit: 10, Window: time.Minute},
	"POST /auth/device/approve":           {Limit: 10, Window: time.Minute},
	"POST /auth/device/refuse":            {Limit: 10, Window: time.Minute},
	"POST /auth/device/pair":              {Limit: 20, Window: time.Minute},
	"GET /auth/device/pair/{id}":          {Limit: 120, Window: time.Minute},
	"POST /auth/device/pair/{id}/approve": {Limit: 20, Window: time.Minute},
	"POST /auth/device/pair/{id}/refuse":  {Limit: 20, Window: time.Minute},
	"DELETE /me/sessions/{id}":            {Limit: 30, Window: time.Minute},
	"POST /me/sessions/{id}":              {Limit: 10, Window: time.Minute},
	"POST /auth/refresh":                  {Limit: 60, Window: time.Minute},
	"POST /me/second-factor":              {Limit: 10, Window: time.Minute},
	"DELETE /me/second-factor":            {Limit: 10, Window: time.Minute},
	"POST /me/second-factor/backup-codes": {Limit: 10, Window: time.Minute},
	"POST /rooms/tickets":                 {Limit: 120, Window: time.Minute},
}

var fixedDeviceSignInSegments = map[string]bool{"lookup": true, "approve": true, "refuse": true, "pair": true}

func addSignInRoutePolicies(policies map[string]RateLimitPolicy) {
	for route, policy := range signInRoutePolicies {
		policies[route] = policy
	}
}

func normalizeSignInRateLimitPath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "auth" && parts[1] == "device" && parts[2] != "" && !fixedDeviceSignInSegments[parts[2]]:
		return "/auth/device/{id}"
	case len(parts) == 4 && parts[0] == "auth" && parts[1] == "device" && parts[2] == "pair" && parts[3] != "":
		return "/auth/device/pair/{id}"
	case len(parts) == 5 && parts[0] == "auth" && parts[1] == "device" && parts[2] == "pair" && parts[3] != "" && (parts[4] == "approve" || parts[4] == "refuse"):
		return "/auth/device/pair/{id}/" + parts[4]
	case len(parts) == 3 && parts[0] == "me" && parts[1] == "sessions" && parts[2] != "":
		return "/me/sessions/{id}"
	}
	return path
}
