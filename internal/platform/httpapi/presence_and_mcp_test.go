package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func TestPresenceThreadIDExtractsBareThreadID(t *testing.T) {
	if got := presenceThreadID("chan_123/thread_456"); got != "thread_456" {
		t.Fatalf("presenceThreadID(channel/thread) = %q, want thread_456", got)
	}
	if got := presenceThreadID("thread_456"); got != "thread_456" {
		t.Fatalf("presenceThreadID(thread) = %q, want thread_456", got)
	}
	if got := presenceItemRoot("proj_1/task_2"); got != "proj_1" {
		t.Fatalf("presenceItemRoot(proj/task) = %q, want proj_1", got)
	}
}

func TestBroadcastPresenceExtractsBareThreadIDAndFilters(t *testing.T) {
	svc := NewRealtimeService(nil, "")
	svc.threadReaders["thread-42"] = threadReaders{users: []string{"user-a", "user-c"}, at: time.Now()}
	alice := &RealtimeClient{UserID: "user-a", viewingSpaceID: "space-1", active: true, place: "thread", itemID: "chan-9/thread-42", Send: make(chan []byte, 4)}
	bob := &RealtimeClient{UserID: "user-b", viewingSpaceID: "space-1", active: true, place: "hub", Send: make(chan []byte, 4)}
	carol := &RealtimeClient{UserID: "user-c", viewingSpaceID: "space-1", active: true, place: "hub", Send: make(chan []byte, 4)}
	svc.Viewers["space-1"] = map[*RealtimeClient]struct{}{alice: {}, bob: {}, carol: {}}

	svc.broadcastPresence("space-1")

	rawBob := <-bob.Send
	var payloadBob struct {
		Viewers []PresenceViewer `json:"viewers"`
	}
	if err := json.Unmarshal(rawBob, &payloadBob); err != nil {
		t.Fatalf("unmarshal bob presence payload: %v", err)
	}
	for _, v := range payloadBob.Viewers {
		if v.UserID == "user-a" && (v.Place != "" || v.ItemID != "") {
			t.Fatalf("expected unauthorized thread place to be cleared for user-b, got %+v", v)
		}
	}

	rawCarol := <-carol.Send
	var payloadCarol struct {
		Viewers []PresenceViewer `json:"viewers"`
	}
	if err := json.Unmarshal(rawCarol, &payloadCarol); err != nil {
		t.Fatalf("unmarshal carol presence payload: %v", err)
	}
	foundCarol := false
	for _, v := range payloadCarol.Viewers {
		if v.UserID == "user-a" && v.Place == "thread" && v.ItemID == "chan-9/thread-42" {
			foundCarol = true
		}
	}
	if !foundCarol {
		t.Fatalf("expected authorized user-c to see Alice's channel/thread place, got %+v", payloadCarol.Viewers)
	}
}

func TestMCPOAuthDiscoveryAndPKCE(t *testing.T) {
	svc := NewMCPOAuthService(nil, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://api.mistysys.com/.well-known/oauth-protected-resource", nil)
	svc.ProtectedResourceMetadata()(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("protected resource metadata status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"resource":"https://api.mistysys.com/mcp"`) {
		t.Fatalf("unexpected protected resource metadata: %s", rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "https://api.mistysys.com/.well-known/oauth-authorization-server", nil)
	svc.AuthorizationServerMetadata()(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("auth server metadata status = %d", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), `"registration_endpoint":"https://api.mistysys.com/oauth/register"`) {
		t.Fatalf("unexpected auth server metadata: %s", rec2.Body.String())
	}

	verifier := strings.Repeat("a", 48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if !security.VerifyPKCES256(verifier, challenge) {
		t.Fatal("expected valid PKCE S256 challenge to verify")
	}
	if security.VerifyPKCES256("wrong-"+verifier, challenge) {
		t.Fatal("expected mismatched PKCE verifier to fail")
	}
}

func TestMCPBearerAuthAndToolsList(t *testing.T) {
	t.Setenv("MISTY_AUTH_SIGNING_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	token, err := signer.MintOAuthAccess("user-1", "mcl_1", "mcp:read mcp:write", "space-1", "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	svc := NewMCPOAuthService(nil, nil)

	// Unauthenticated request returns 401 with WWW-Authenticate resource_metadata
	unauthRec := httptest.NewRecorder()
	unauthReq := httptest.NewRequest(http.MethodPost, "https://api.mistysys.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	svc.MCPStreamableHTTP()(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized || !strings.Contains(unauthRec.Header().Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Fatalf("expected 401 with WWW-Authenticate, got %d %q", unauthRec.Code, unauthRec.Header().Get("WWW-Authenticate"))
	}

	// Authenticated tools/list returns all 8 scoped tools
	authRec := httptest.NewRecorder()
	authReq := httptest.NewRequest(http.MethodPost, "https://api.mistysys.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	authReq.Header.Set("Authorization", "Bearer "+token)
	svc.MCPStreamableHTTP()(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for tools/list, got %d: %s", authRec.Code, authRec.Body.String())
	}
	for _, tool := range []string{"list_channels", "list_threads", "read_thread", "post_message", "list_tasks", "create_task", "read_note", "list_artifacts"} {
		if !strings.Contains(authRec.Body.String(), `"`+tool+`"`) {
			t.Fatalf("expected tool %s in tools/list response: %s", tool, authRec.Body.String())
		}
	}
}
