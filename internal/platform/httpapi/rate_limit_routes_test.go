package api

import "testing"

func TestRateLimitRoutesFoldIntoOneKeyPerRoute(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/v1/login", "/login"},
		{"/v1/auth/reset", "/auth/reset"},
		{"/login", "/login"},
		{"/v1", "/"},
		{"", "/"},
		{"   /v1/auth/forgot   ", "/auth/forgot"},
		{"/v1/auth/device/dsi_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG", "/auth/device/{id}"},
		{"/v1/auth/device/lookup", "/auth/device/lookup"},
		{"/v1/auth/device/approve", "/auth/device/approve"},
		{"/v1/auth/device", "/auth/device"},
		{"/v1/me/sessions/ses_0123456789abcdef0123456789abcdef", "/me/sessions/{id}"},
		{"/v1/me/sessions", "/me/sessions"},
		{"/v1/spaces/space_abcdefabcdefabcdef/invitations", "/spaces/{spaceID}/invitations"},
		{"/v1/me/computers/dev_00000001-0000-4000-8000-000000000000/requests", "/me/computers/{id}/requests"},
		{"/v1/me/files/transfers", "/me/files/transfers"},
		{"/v1/me/files/transfers/abc", "/me/files/transfers/{id}"},
		{"/v1/me/files/transfers/abc/parts/12", "/me/files/transfers/{id}/parts/{part}"},
	}
	for _, c := range cases {
		if got := normalizeSignInRateLimitPath(NormalizeRateLimitPath(c.path)); got != c.want {
			t.Errorf("%q normalized to %q, want %q", c.path, got, c.want)
		}
	}
}

func TestSignInRoutesHaveRateLimits(t *testing.T) {
	limiter := NewAPIRateLimiter()
	for route := range signInRoutePolicies {
		if _, ok := limiter.RoutePolicies[route]; !ok {
			t.Fatalf("%s has no rate limit", route)
		}
	}
}
