package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func newOwnerSyncTestRouter(database *db.Database) http.Handler {
	r := chi.NewRouter()
	r.Use(accounts.SessionMiddleware)
	r.Get("/v1/me/agent-sessions", ListOwnerAgentSessions(database))
	r.Put("/v1/me/agent-sessions", PutOwnerAgentSession(database))
	r.Get("/v1/me/bots", ListOwnerBots(database))
	r.Put("/v1/me/bots", PutOwnerBot(database))
	r.Get("/v1/me/work-sync", GetWorkSync(database))
	r.Put("/v1/me/work-sync", PutWorkSync(database))
	return r
}

func mintBoundSession(t *testing.T, database *db.Database, userID string) testkit.BoundSession {
	t.Helper()
	t.Setenv("MISTY_AUTH_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32)))
	verifier, err := security.DPoPVerifierFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	accounts.UseDPoP(verifier)
	key := testkit.NewProofKey()
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := database.CreateBoundSession(t.Context(), db.NewSession{
		SessionHash: security.HashToken(sid),
		RefreshHash: security.HashToken(sid + "r"),
		UserID:      userID,
		JKT:         key.Thumbprint(),
		Name:        "test",
		Client:      db.SessionClientDesktop,
		Platform:    "macos",
		Expires:     expires,
	}, db.SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	access, err := signer.Mint(userID, sid, "access", key.Thumbprint(), expires)
	if err != nil {
		t.Fatal(err)
	}
	return testkit.BoundSession{Access: access, Key: key}
}

func doOwnerJSON(t *testing.T, h http.Handler, sess testkit.BoundSession, deviceID, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "http://example.test"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if sess.Access != "" {
		req.Header.Set("Authorization", "DPoP "+sess.Access)
		req.Header.Set("DPoP", sess.Key.ProofFor(method, "http://example.test"+path, sess.Access))
	}
	if deviceID != "" {
		req.Header.Set(DeviceHeader, deviceID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestOwnerSyncHTTPRoutes(t *testing.T) {
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername("http_owner", "http_owner@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	cookie := mintBoundSession(t, database, user.ID)
	router := newOwnerSyncTestRouter(database)

	const devA = "dev_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	// Creating a Bot without an active Space must fail with 400 space_required.
	if rec := doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_1", "default_device_id": devA, "name": "Harbor", "thread_id": "th_1",
		"provider": "claude", "model": "opus", "instructions": "Watch the harbor.",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT /v1/me/bots without space = %d (%s)", rec.Code, rec.Body.String())
	}

	if _, err := database.CreateSpace(t.Context(), user.ID, "Harbor Space", ""); err != nil {
		t.Fatal(err)
	}

	// Every Bot's card is signed, however little it allows.
	if rec := doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_1", "default_device_id": devA, "name": "Harbor", "thread_id": "th_1",
		"provider": "claude", "model": "opus", "instructions": "Watch the harbor.",
	}); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"card_signature_required"`) {
		t.Fatalf("unsigned PUT /v1/me/bots = %d (%s)", rec.Code, rec.Body.String())
	}

	// A long list of workspaces is bigger than most requests may be.
	long := map[string]any{"expected_revision": 0, "workspaces": []map[string]string{{"id": "w1", "name": strings.Repeat("n", 9000)}}}
	if rec := doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/work-sync", long); rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/work-sync with 9 KB = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doOwnerJSON(t, router, cookie, "", http.MethodGet, "/v1/me/work-sync", nil); rec.Code != http.StatusOK || rec.Body.Len() < 9000 {
		t.Fatalf("GET /v1/me/work-sync = %d with %d bytes", rec.Code, rec.Body.Len())
	}
}
