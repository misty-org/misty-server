package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPartsHaveTheirOwnRequestLimit(t *testing.T) {
	guard := NewAbuseGuard(AbusePolicy{TotalLimit: 2, TotalWindow: time.Minute, StrikesBeforeBlock: 1000, StrikeWindow: time.Minute,
		BaseBlock: time.Minute, MaxBlock: time.Minute})
	limiter := NewAPIRateLimiter().WithAbuseGuard(guard)
	handler := guard.Middleware(limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	do := func(method, path string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec.Code
	}
	for part := range filePartLimit {
		if code := do(http.MethodPut, fmt.Sprintf("/v1/me/files/transfers/transfer-%d/parts/%d", part%3, part)); code != http.StatusNoContent {
			t.Fatalf("part %d: %d", part, code)
		}
	}
	if code := do(http.MethodPut, "/v1/me/files/transfers/another/parts/1"); code != http.StatusTooManyRequests {
		t.Fatalf("one address may send parts without end: %d", code)
	}
	if code := do(http.MethodGet, "/v1/me/files/transfers/another/parts/1"); code != http.StatusNoContent {
		t.Fatalf("reading is held up by sending: %d", code)
	}
	if code := do(http.MethodPost, "/v1/me/files/transfers/another/parts/1"); code != http.StatusNoContent {
		t.Fatalf("another method: %d", code)
	}
	_ = do(http.MethodGet, "/v1/me")
	if code := do(http.MethodGet, "/v1/me"); code != http.StatusTooManyRequests {
		t.Fatalf("the total no longer counts other requests: %d", code)
	}
}

func TestBusyFilesBlockNobody(t *testing.T) {
	guard := NewAbuseGuard(DefaultAbusePolicy())
	limiter := NewAPIRateLimiter().WithAbuseGuard(guard)
	handler := guard.Middleware(limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	do := func(method, path string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec.Code
	}
	for _, route := range []struct{ method, path, policy string }{
		{http.MethodPost, "/v1/me/computers/" + hostTestLaptop + "/requests", "POST /me/computers/{id}/requests"},
		{http.MethodPost, "/v1/me/files/transfers", "POST /me/files/transfers"},
		{http.MethodDelete, "/v1/me/files/transfers/one", "DELETE /me/files/transfers/{id}"},
		{http.MethodGet, "/v1/me/files/transfers/one/parts/1", "GET /me/files/transfers/{id}/parts/{part}"},
	} {
		limit, refused := filesRoutePolicies[route.policy].Limit, 0
		for range limit + 200 {
			if do(route.method, route.path) == http.StatusTooManyRequests {
				refused++
			}
		}
		if refused != 200 {
			t.Errorf("%s: %d of %d refused, want 200", route.policy, refused, limit+200)
		}
	}
	if code := do(http.MethodGet, "/v1/me"); code != http.StatusNoContent {
		t.Errorf("another request from the address: %d", code)
	}
	if code := do(http.MethodPut, "/v1/me/files/transfers/one/parts/1"); code != http.StatusNoContent {
		t.Errorf("a part of a running transfer: %d", code)
	}
}
