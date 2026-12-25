package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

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

func TestRequestsToAComputerHaveTheirOwnLimitAndBlockNobody(t *testing.T) {
	guard := NewAbuseGuard(DefaultAbusePolicy())
	limiter := NewAPIRateLimiter().WithAbuseGuard(guard)
	handler := guard.Middleware(limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	do := func(method, path string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec.Code
	}
	refused := 0
	for range computerRequestLimit + 200 {
		if do(http.MethodPost, "/v1/me/computers/"+hostTestLaptop+"/requests") == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 200 {
		t.Errorf("%d of %d refused, want 200", refused, computerRequestLimit+200)
	}
	if code := do(http.MethodGet, "/v1/me"); code != http.StatusNoContent {
		t.Errorf("another request from the address: %d", code)
	}
}

func TestTheTotalLimitLeavesOnlyRequestsToAComputerOut(t *testing.T) {
	guard := NewAbuseGuard(AbusePolicy{TotalLimit: 2, TotalWindow: time.Minute, StrikesBeforeBlock: 1000, StrikeWindow: time.Minute,
		BaseBlock: time.Minute, MaxBlock: time.Minute})
	handler := guard.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	do := func(method, path string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec.Code
	}
	for range 10 {
		if code := do(http.MethodPost, "/v1/me/computers/"+hostTestLaptop+"/requests"); code != http.StatusNoContent {
			t.Fatalf("a request to a computer: %d", code)
		}
	}
	for at, want := range []int{http.StatusNoContent, http.StatusNoContent, http.StatusTooManyRequests} {
		if code := do(http.MethodGet, "/v1/me"); code != want {
			t.Fatalf("request %d: %d, want %d", at, code, want)
		}
	}
}
