package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func limited(status func(*http.Request) int) (func(method, path, credential string) int, *APIRateLimiter) {
	guard := NewAbuseGuard(DefaultAbusePolicy())
	limiter := NewAPIRateLimiter().WithAbuseGuard(guard)
	handler := guard.Middleware(limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status(r)) })))
	return func(method, path, credential string) int {
		request := httptest.NewRequest(method, path, nil)
		if credential != "" {
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, request)
		return rec.Code
	}, limiter
}

// Forty agents on one computer each call a hundred tools in a minute. Each call asks first and then acts.
func TestManyAgentsOnOneComputerWorkAtOnce(t *testing.T) {
	do, _ := limited(func(*http.Request) int { return http.StatusOK })
	for call := range 100 {
		for run := range 40 {
			pass := fmt.Sprintf("%s%d", db.RunPassTokenPrefix, run)
			for _, path := range []string{"/v1/me/runs/check", "/v1/spaces/space_1/tasks"} {
				if code := do(http.MethodPost, path, pass); code != http.StatusOK {
					t.Fatalf("run %d, call %d, %s: %d", run, call, path, code)
				}
			}
		}
	}
	if code := do(http.MethodGet, "/v1/me", "the person's own session"); code != http.StatusOK {
		t.Errorf("the person's own request: %d", code)
	}
}

func TestOneRunThatNeverStopsAskingSlowsOnlyItself(t *testing.T) {
	do, _ := limited(func(*http.Request) int { return http.StatusOK })
	refused := 0
	for range agentRequestLimit + 100 {
		if do(http.MethodPost, "/v1/me/runs/check", db.RunPassTokenPrefix+"loops") == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 100 {
		t.Errorf("%d refused, want 100", refused)
	}
	if code := do(http.MethodPost, "/v1/me/runs/check", db.RunPassTokenPrefix+"other"); code != http.StatusOK {
		t.Errorf("another run: %d", code)
	}
}

// The background program starts, follows and ends every run on its computer with one credential.
func TestAComputerHasRoomForAllOfItsRuns(t *testing.T) {
	do, _ := limited(func(*http.Request) int { return http.StatusOK })
	refused := 0
	for range agentHostRequestLimit + 100 {
		if do(http.MethodPost, "/v1/me/runs", "the computer's") == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 100 {
		t.Errorf("%d refused, want 100", refused)
	}
	if code := do(http.MethodPost, "/v1/me/runs", "another computer's"); code != http.StatusOK {
		t.Errorf("another computer: %d", code)
	}
}

func TestGuessingRunPassesGetsAnAddressBlocked(t *testing.T) {
	do, _ := limited(func(*http.Request) int { return http.StatusUnauthorized })
	tries := 0
	for ; tries < 5000; tries++ {
		if do(http.MethodGet, "/v1/spaces/space_1/tasks", fmt.Sprintf("%s%d", db.RunPassTokenPrefix, tries)) == http.StatusTooManyRequests {
			break
		}
	}
	if want := agentRefusedLimit + DefaultAbusePolicy().StrikesBeforeBlock; tries != want {
		t.Errorf("blocked after %d tries, want %d", tries, want)
	}
}

func TestANewThingDoesNotNeedANewLimiter(t *testing.T) {
	do, limiter := limited(func(*http.Request) int { return http.StatusOK })
	for n := range 20 {
		do(http.MethodGet, fmt.Sprintf("/v1/me/pages/page_%032d", n), "session")
	}
	if len(limiter.Limiters) != 1 {
		t.Errorf("%d limiters for one kind of request", len(limiter.Limiters))
	}
}

func TestSomethingLikeAPassGetsNoMoreTriesToSignIn(t *testing.T) {
	for name, show := range map[string]func(*http.Request, string){
		"another scheme": func(r *http.Request, pass string) { r.Header.Set("Authorization", "DPoP "+pass) },
		"no real scheme": func(r *http.Request, pass string) { r.Header.Set("Authorization", "Basic "+pass) },
		"a cookie":       func(r *http.Request, pass string) { r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: pass}) },
	} {
		limiter := NewAPIRateLimiter()
		handler := limiter.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		tried := 0
		for range 100 {
			request := httptest.NewRequest(http.MethodPost, "/v1/login", nil)
			show(request, db.RunPassTokenPrefix+"made-up")
			rec := httptest.NewRecorder()
			if handler.ServeHTTP(rec, request); rec.Code == http.StatusOK {
				tried++
			}
		}
		if want := limiter.RoutePolicies["POST /login"].Limit; tried != want {
			t.Errorf("%s: %d tries to sign in, want %d", name, tried, want)
		}
	}
}
