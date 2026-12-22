package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	r.Get("/v1/me/capabilities", GetCapabilities(database))
	r.Get("/v1/me/device-keys", ListDeviceKeys(database))
	r.Put("/v1/me/device-keys", PutDeviceKey(database))
	r.Post("/v1/me/devices/{deviceID}/revoke", RevokeDevice(database, nil))
	r.Get("/v1/me/recovery-bundle", GetRecoveryBundle(database))
	r.Put("/v1/me/recovery-bundle", PutRecoveryBundle(database))
	r.Get("/v1/me/encrypted-blobs", ListEncryptedBlobs(database))
	r.Put("/v1/me/encrypted-blobs", PutEncryptedBlob(database))
	r.Delete("/v1/me/encrypted-blobs", DeleteEncryptedBlob(database))
	r.Get("/v1/me/encrypted-blobs/{blobID}", GetEncryptedBlob(database))
	r.Get("/v1/me/workspaces", ListOwnerWorkspaces(database))
	r.Put("/v1/me/workspaces", PutOwnerWorkspace(database))
	r.Get("/v1/me/agent-sessions", ListOwnerAgentSessions(database))
	r.Put("/v1/me/agent-sessions", PutOwnerAgentSession(database))
	r.Post("/v1/me/runs", CreateOwnerRun(database))
	r.Get("/v1/me/runs/{runID}/events", ListOwnerRunEvents(database))
	r.Post("/v1/me/runs/{runID}/events", AppendOwnerRunEvents(database))
	r.Get("/v1/me/bots", ListOwnerBots(database))
	r.Put("/v1/me/bots", PutOwnerBot(database))
	r.Get("/v1/me/bots/{botID}/delegations", ListOwnerBotDelegations(database))
	r.Put("/v1/me/bots/{botID}/delegations", PutOwnerBotDelegation(database))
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

func TestOwnerSyncAndVaultHTTPRoutes(t *testing.T) {
	database := testkit.OpenDatabase(t)
	user, err := database.CreateUserWithUsername("http_owner", "http_owner@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	cookie := mintBoundSession(t, database, user.ID)
	router := newOwnerSyncTestRouter(database)

	// 1. Capabilities + X-Misty-Server-Id header.
	rec := doOwnerJSON(t, router, cookie, "", http.MethodGet, "/v1/me/capabilities", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/capabilities = %d (%s)", rec.Code, rec.Body.String())
	}
	serverID := rec.Header().Get(ServerIDHeader)
	if serverID == "" {
		t.Fatal("missing X-Misty-Server-Id header")
	}
	var caps struct {
		ServerID     string   `json:"server_id"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil || caps.ServerID != serverID || len(caps.Capabilities) == 0 {
		t.Fatalf("unexpected capabilities body: %s", rec.Body.String())
	}

	// 2. Device key enrollment, recovery bundle, encrypted blob upload & revocation.
	const devA = "dev_aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/device-keys", map[string]any{
		"device_id":       devA,
		"public_key_jwk":  map[string]string{"kty": "EC", "crv": "P-256"},
		"key_fingerprint": "fp_a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/device-keys = %d (%s)", rec.Code, rec.Body.String())
	}

	rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/recovery-bundle", map[string]any{
		"version":                1,
		"wrapped_key_ciphertext": base64.StdEncoding.EncodeToString([]byte("wrapped-recovery")),
		"kdf_params":             map[string]any{"alg": "argon2id"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/recovery-bundle = %d (%s)", rec.Code, rec.Body.String())
	}

	rec = doOwnerJSON(t, router, cookie, devA, http.MethodPut, "/v1/me/encrypted-blobs", map[string]any{
		"id":                "blob_1",
		"kind":              "memory",
		"object_id":         "mem_1",
		"expected_revision": 0,
		"aad_metadata":      map[string]string{"v": "1"},
		"ciphertext":        base64.StdEncoding.EncodeToString([]byte("encrypted-bytes")),
		"wrapped_keys_json": map[string]string{devA: "wk1"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/encrypted-blobs = %d (%s)", rec.Code, rec.Body.String())
	}

	// Stale revision conflict -> 409.
	rec = doOwnerJSON(t, router, cookie, devA, http.MethodPut, "/v1/me/encrypted-blobs", map[string]any{
		"id":                "blob_1",
		"kind":              "memory",
		"object_id":         "mem_1",
		"expected_revision": 0,
		"ciphertext":        base64.StdEncoding.EncodeToString([]byte("encrypted-bytes-2")),
		"wrapped_keys_json": map[string]string{devA: "wk2"},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale PUT /v1/me/encrypted-blobs = %d, want 409", rec.Code)
	}

	// Revoke device -> immediate 403 on blob read.
	rec = doOwnerJSON(t, router, cookie, "", http.MethodPost, "/v1/me/devices/"+devA+"/revoke", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/me/devices/{id}/revoke = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doOwnerJSON(t, router, cookie, devA, http.MethodGet, "/v1/me/encrypted-blobs/blob_1", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET revoked blob = %d, want 403", rec.Code)
	}

	// 3. Workspaces, sessions, idempotent runs, ordered run events, bots, delegations.
	rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/workspaces", map[string]any{
		"id": "ws_1", "device_id": devA, "name": "Orbit", "expected_revision": 0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/workspaces = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/agent-sessions", map[string]any{
		"id": "sess_1", "workspace_id": "ws_1", "device_id": devA, "engine_id": "claude", "title": "T",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/agent-sessions = %d (%s)", rec.Code, rec.Body.String())
	}
	runBody := map[string]any{
		"id": "run_1", "request_id": "req_1", "request_hash": "h1",
		"session_id": "sess_1", "workspace_id": "ws_1", "device_id": devA,
	}
	if rec = doOwnerJSON(t, router, cookie, "", http.MethodPost, "/v1/me/runs", runBody); rec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/runs = %d, want 201", rec.Code)
	}
	if rec = doOwnerJSON(t, router, cookie, "", http.MethodPost, "/v1/me/runs", runBody); rec.Code != http.StatusOK {
		t.Fatalf("replay POST /v1/me/runs = %d, want 200", rec.Code)
	}
	runBody["request_hash"] = "h2"
	if rec = doOwnerJSON(t, router, cookie, "", http.MethodPost, "/v1/me/runs", runBody); rec.Code != http.StatusConflict {
		t.Fatalf("conflict POST /v1/me/runs = %d, want 409", rec.Code)
	}

	rec = doOwnerJSON(t, router, cookie, "", http.MethodPost, "/v1/me/runs/run_1/events", map[string]any{
		"events": []map[string]any{
			{"seq": 1, "kind": "accepted", "payload_json": map[string]any{}},
			{"seq": 2, "kind": "running", "payload_json": map[string]any{}},
			{"seq": 2, "kind": "running", "payload_json": map[string]any{}},
			{"seq": 3, "kind": "completed", "payload_json": map[string]any{}},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/me/runs/run_1/events = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doOwnerJSON(t, router, cookie, "", http.MethodGet, "/v1/me/runs/run_1/events?after_seq=1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/runs/run_1/events = %d", rec.Code)
	}
	var evResp struct {
		Events []db.OwnerRunEvent `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &evResp); err != nil || len(evResp.Events) != 2 || evResp.Events[0].Seq != 2 {
		t.Fatalf("unexpected events response: %s", rec.Body.String())
	}

	if rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/bots", map[string]any{
		"id": "bot_1", "home_device_id": devA, "name": "Harbor", "thread_id": "th_1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/bots = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec = doOwnerJSON(t, router, cookie, "", http.MethodPut, "/v1/me/bots/bot_1/delegations", map[string]any{
		"id": "del_1", "parent_request_id": "req_1", "child_device_id": devA,
		"child_workspace_id": "ws_1", "child_session_id": "sess_1", "child_run_id": "run_1",
	}); rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/bots/bot_1/delegations = %d (%s)", rec.Code, rec.Body.String())
	}
}
