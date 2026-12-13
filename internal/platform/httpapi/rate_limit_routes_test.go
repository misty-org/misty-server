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
		{"/v1/spaces/space_abcdefabcdefabcdef/integrations/int_abcdefghijklmnopqrstuvwxyz/token", "/spaces/{spaceID}/integrations/{id}/token"},
		{"/v1/spaces/space_abcdefabcdefabcdef/notes/note_abcdefabcdefabcdef/collaboration-ticket", "/spaces/{spaceID}/notes/{id}/collaboration-ticket"},
		{"/v1/spaces/space_abcdefabcdefabcdef/invitations", "/spaces/{spaceID}/invitations"},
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

func TestVoiceTokensAreRateLimited(t *testing.T) {
	policy, ok := NewAPIRateLimiter().RoutePolicies["POST /spaces/{spaceID}/core/voice-token"]
	if !ok || policy.Limit != 12 {
		t.Fatalf("voice tokens = %+v, %v; want 12 a minute", policy, ok)
	}
}
