package integration

import (
	"bytes"
	"encoding/json"
	"github.com/misty-org/misty-server/internal/platform/security"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

const sessionCookieName = "misty_session"

func openIntegrationDatabase(t *testing.T) *db.Database {
	t.Helper()
	return testkit.OpenDatabase(t)
}

func performJSONRequest(t *testing.T, handler http.HandlerFunc, method string, path string, body any, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatalf("json.NewEncoder() error = %v", err)
		}
	}

	req := httptest.NewRequest(method, path, &payload)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	req.Header.Set("DPoP", clientKey.Proof(method, path, ""))

	rec := httptest.NewRecorder()
	accounts.SessionMiddleware(handler).ServeHTTP(rec, req)
	return rec
}

var clientKey = testkit.NewProofKey()

func performTokenJSONRequest(t *testing.T, handler http.HandlerFunc, method string, path string, body any, scheme, token string) *httptest.ResponseRecorder {
	t.Helper()

	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatalf("json.NewEncoder() error = %v", err)
		}
	}

	req := httptest.NewRequest(method, path, &payload)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", scheme+" "+token)
	req.Header.Set("DPoP", clientKey.Proof(method, path, token))

	rec := httptest.NewRecorder()
	accounts.SessionMiddleware(handler).ServeHTTP(rec, req)
	return rec
}

func decodeJSONResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v; body = %q", err, rec.Body.String())
	}
	return payload
}

func requireCookie(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()

	resp := rec.Result()
	defer resp.Body.Close()

	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}

	t.Fatalf("cookie %q not found", name)
	return nil
}

func inviteToRegister(t *testing.T, database *db.Database, ownerID, email string) {
	t.Helper()
	space, err := database.TestingCreateSpace(t.Context(), ownerID, "Invitations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.InviteToSpaceWithToken(t.Context(), ownerID, space.ID, email, security.HashToken("invite-"+email)); err != nil {
		t.Fatal(err)
	}
}
