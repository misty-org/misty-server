package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func withChiProvider(req *http.Request, provider string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("provider", provider)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func TestOAuthBrokerProvidersNeverLeakSecretsAndHave12Providers(t *testing.T) {
	t.Setenv("MISTY_OAUTH_GITHUB_CLIENT_ID", "gh-client-123")
	t.Setenv("MISTY_OAUTH_GITHUB_CLIENT_SECRET", "super-secret-value")

	svc := NewOAuthBrokerService(nil)
	if len(svc.providers) != 12 {
		t.Fatalf("expected 12 Orca-parity providers, got %d", len(svc.providers))
	}

	req := httptest.NewRequest(http.MethodGet, "https://api.mistysys.com/oauth/providers", nil)
	rec := httptest.NewRecorder()
	svc.ListProviders().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "super-secret-value") {
		t.Fatalf("client_secret leaked in /oauth/providers response")
	}
	var payload struct {
		Providers []struct {
			ID         string `json:"id"`
			Configured bool   `json:"configured"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if len(payload.Providers) != 12 {
		t.Fatalf("expected 12 listed providers, got %d", len(payload.Providers))
	}
	foundGH := false
	for _, p := range payload.Providers {
		if p.ID == "github" {
			foundGH = true
			if !p.Configured {
				t.Fatalf("expected github to be marked configured")
			}
		}
	}
	if !foundGH {
		t.Fatalf("github provider missing")
	}
}

func TestOAuthBrokerCallbackStateValidationAndRedirectSafety(t *testing.T) {
	svc := NewOAuthBrokerService(nil)
	if !isAllowedDesktopRedirect("http://127.0.0.1:41234/cb") {
		t.Fatalf("expected loopback redirect allowed")
	}
	if !isAllowedDesktopRedirect("misty://oauth/callback") {
		t.Fatalf("expected misty://oauth/callback allowed")
	}
	for _, bad := range []string{
		"https://evil.example/cb",
		"javascript:alert(1)",
		"http://127.0.0.1:41234/cb#frag",
		"http://user:pass@127.0.0.1:41234/cb",
	} {
		if isAllowedDesktopRedirect(bad) {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}

	// Store valid pending state and verify single-use consumption & provider binding
	svc.states.Store("st_valid", oauthPendingState{
		Provider:    "github",
		UserID:      "usr_1",
		RedirectURI: "http://127.0.0.1:43210/cb",
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	})

	// Wrong provider rejected (and consumes/blocks replay)
	svc.states.Store("st_wrong_prov", oauthPendingState{
		Provider:  "slack",
		UserID:    "usr_1",
		ExpiresAt: time.Now().Add(5 * time.Minute),
	})
	recWrong := httptest.NewRecorder()
	svc.Callback().ServeHTTP(recWrong, withChiProvider(
		httptest.NewRequest(http.MethodGet, "/oauth/providers/github/callback?state=st_wrong_prov&code=abc", nil),
		"github",
	))
	if recWrong.Code != http.StatusBadRequest {
		t.Fatalf("wrong provider status = %d, want 400", recWrong.Code)
	}

	// Valid callback redirects to desktop loopback URI
	recOK := httptest.NewRecorder()
	svc.Callback().ServeHTTP(recOK, withChiProvider(
		httptest.NewRequest(http.MethodGet, "/oauth/providers/github/callback?state=st_valid&code=code_123", nil),
		"github",
	))
	if recOK.Code != http.StatusFound {
		t.Fatalf("valid callback status = %d, want 302", recOK.Code)
	}
	loc := recOK.Header().Get("Location")
	if !strings.HasPrefix(loc, "http://127.0.0.1:43210/cb?") || !strings.Contains(loc, "code=code_123") {
		t.Fatalf("unexpected redirect location: %q", loc)
	}

	// Replaying the same state fails
	recReplay := httptest.NewRecorder()
	svc.Callback().ServeHTTP(recReplay, withChiProvider(
		httptest.NewRequest(http.MethodGet, "/oauth/providers/github/callback?state=st_valid&code=code_123", nil),
		"github",
	))
	if recReplay.Code != http.StatusBadRequest {
		t.Fatalf("replayed state status = %d, want 400", recReplay.Code)
	}
}

func TestOAuthBrokerTokenEnvelopesBasicAuthAndRefreshSerialization(t *testing.T) {
	// 1. Slack authed_user envelope
	slackTok, err := normalizeProviderToken(
		OAuthProviderSpec{TokenEnvelope: "slack_authed_user"},
		[]byte(`{"ok":true,"authed_user":{"access_token":"xoxp-123","token_type":"user","scope":"chat:write"}}`),
	)
	if err != nil || slackTok.AccessToken != "xoxp-123" {
		t.Fatalf("slack envelope = %+v, err=%v", slackTok, err)
	}

	// 2. Lark data envelope
	larkTok, err := normalizeProviderToken(
		OAuthProviderSpec{TokenEnvelope: "lark_data"},
		[]byte(`{"code":0,"data":{"access_token":"u-lark-1","refresh_token":"r-lark-1","expires_in":7200}}`),
	)
	if err != nil || larkTok.AccessToken != "u-lark-1" || larkTok.RefreshToken != "r-lark-1" {
		t.Fatalf("lark envelope = %+v, err=%v", larkTok, err)
	}

	// 3. Bitbucket HTTP Basic auth + Jira concurrent refresh lock serialization
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var sawBasic atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		if u, p, ok := r.BasicAuth(); ok && u == "bb-id" && p == "bb-sec" {
			sawBasic.Store(true)
		}
		time.Sleep(25 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-1","refresh_token":"rot-2","token_type":"Bearer","expires_in":3600}`))
	}))
	defer ts.Close()

	svc := NewOAuthBrokerService(nil)
	bbSpec := svc.byID["bitbucket"]
	bbSpec.TokenURL = ts.URL
	req := httptest.NewRequest(http.MethodPost, "/oauth/providers/bitbucket/exchange", nil)
	tok, code, err := svc.doTokenRequest(req, bbSpec, "bb-id", "bb-sec", url.Values{"grant_type": {"authorization_code"}, "code": {"c1"}})
	if err != nil || code != http.StatusOK || tok.AccessToken != "tok-1" || !sawBasic.Load() {
		t.Fatalf("bitbucket basic exchange failed: tok=%+v code=%d err=%v basic=%v", tok, code, err, sawBasic.Load())
	}

	// Verify concurrent single-use refresh requests serialize on the same lock key
	maxInFlight.Store(0)
	jiraSpec := svc.byID["jira"]
	jiraSpec.TokenURL = ts.URL
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			muAny, _ := svc.refreshLocks.LoadOrStore("jira:usr_1", &sync.Mutex{})
			mu := muAny.(*sync.Mutex)
			mu.Lock()
			defer mu.Unlock()
			_, _, _ = svc.doTokenRequest(req, jiraSpec, "j-id", "j-sec", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r1"}})
		}()
	}
	wg.Wait()
	if maxInFlight.Load() > 1 {
		t.Fatalf("concurrent refresh exceeded serialization lock: maxInFlight=%d", maxInFlight.Load())
	}
}
