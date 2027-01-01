package app

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func clearServerOwnerTables(t *testing.T, database *db.Database) {
	t.Helper()
	err := database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM server_owner_codes`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM server_owner`)
		return err
	})
	if err != nil {
		t.Fatalf("clear server_owner tables: %v", err)
	}
}

func TestOptionalOwnerEmailAndGoogleOAuthSettings(t *testing.T) {
	applyProductionSettings(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	if err := ValidateSettings(); err != nil {
		t.Fatalf("ValidateSettings() without owner email or Google = %v, want nil", err)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "only-id")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_SECRET") {
		t.Fatalf("half-configured Google (ID only) = %v, want GOOGLE_CLIENT_SECRET error", err)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "only-secret")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") {
		t.Fatalf("half-configured Google (secret only) = %v, want GOOGLE_CLIENT_ID error", err)
	}

	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	t.Setenv("MISTY_OWNER_EMAIL", "not-an-email")
	if err := ValidateSettings(); err == nil || !strings.Contains(err.Error(), "MISTY_OWNER_EMAIL") {
		t.Fatalf("invalid MISTY_OWNER_EMAIL = %v, want error", err)
	}
}

func TestAuthOwnerCodeCreatesOwnerSessionAndUpdatesCapabilities(t *testing.T) {
	s := apitest.Start(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	t.Setenv("MISTY_OPEN_SIGNUP", "off")
	clearServerOwnerTables(t, s.Database)
	t.Cleanup(func() { clearServerOwnerTables(t, s.Database) })

	anon := s.Anonymous()
	capsBefore := anon.Do(http.MethodGet, "/v1/server/capabilities", nil).Want(http.StatusOK)
	if got := capsBefore.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("capabilities Cache-Control = %q, want no-store", got)
	}
	if capsBefore.Map()["has_owner"] != false || capsBefore.Map()["google_sign_in"] != true {
		t.Fatalf("capabilities before claim = %s", capsBefore.Body.String())
	}

	code, err := s.Database.IssueServerOwnerCode(context.Background(), 30*time.Minute)
	if err != nil {
		t.Fatalf("IssueServerOwnerCode() error = %v", err)
	}

	// Wrong code fails and does not create user.
	wrong := anon.Do(http.MethodPost, "/v1/auth/owner-code", map[string]string{
		"code":     "AAAA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH",
		"username": "first_owner",
		"email":    "first_owner_" + code[:4] + "@example.com",
		"password": "correct horse!",
	})
	if wrong.Want(http.StatusBadRequest).Map()["code"] != "invalid_owner_code" {
		t.Fatalf("wrong owner code = %s", wrong.Body.String())
	}

	// Valid code creates owner + DPoP-bound session even with MISTY_OPEN_SIGNUP=off.
	ownerEmail := "owner_" + strings.ToLower(code[:8]) + "@example.com"
	ownerName := "owner_" + strings.ToLower(strings.ReplaceAll(code[:9], "-", ""))
	created := anon.Do(http.MethodPost, "/v1/auth/owner-code", map[string]string{
		"code":     code,
		"username": ownerName,
		"email":    ownerEmail,
		"password": "correct horse!",
	}, desktopTransport).Want(http.StatusCreated)
	payload := created.Map()
	if payload["user_id"] == "" || payload["provider"] != "misty" || payload["email"] != ownerEmail {
		t.Fatalf("owner-code response = %s", created.Body.String())
	}
	anon.Token = created.Header().Get("X-Misty-Access-Token")
	if anon.Token == "" {
		t.Fatal("owner-code did not issue DPoP access token")
	}

	me := anon.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map()
	if me["server_owner"] != true {
		t.Fatalf("/v1/me server_owner = %v, want true", me["server_owner"])
	}

	capsAfter := s.Anonymous().Do(http.MethodGet, "/v1/server/capabilities", nil).Want(http.StatusOK).Map()
	if capsAfter["has_owner"] != true {
		t.Fatalf("capabilities after claim = %v, want has_owner=true", capsAfter)
	}

	// Reusing the code now returns 409 server_already_owned.
	again := s.Anonymous().Do(http.MethodPost, "/v1/auth/owner-code", map[string]string{
		"code":     code,
		"username": "second_owner",
		"email":    "second_" + ownerEmail,
		"password": "correct horse!",
	})
	if again.Want(http.StatusConflict).Map()["code"] != "server_already_owned" {
		t.Fatalf("second owner-code redeem = %s", again.Body.String())
	}
}

func TestMeOwnerCodeAndServerStatusAccessControl(t *testing.T) {
	s := apitest.Start(t)
	t.Setenv("MISTY_OWNER_EMAIL", "")
	clearServerOwnerTables(t, s.Database)
	t.Cleanup(func() { clearServerOwnerTables(t, s.Database) })

	alice := s.Person("alice_owner")
	bob := s.Person("bob_member")

	// Unauthenticated and non-owner requests to /v1/server/status are rejected.
	s.Anonymous().Do(http.MethodGet, "/v1/server/status", nil).Want(http.StatusUnauthorized)
	if denied := bob.Do(http.MethodGet, "/v1/server/status", nil); denied.Want(http.StatusForbidden).Map()["code"] != "not_server_owner" {
		t.Fatalf("non-owner status = %s", denied.Body.String())
	}

	// Alice claims ownership using /v1/me/owner-code.
	code, err := s.Database.IssueServerOwnerCode(context.Background(), 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	alice.Do(http.MethodPost, "/v1/me/owner-code", map[string]string{"code": code}).Want(http.StatusNoContent)

	// Bob still gets 403; Alice gets 200 with full ServerStatus shape.
	bob.Do(http.MethodGet, "/v1/server/status", nil).Want(http.StatusForbidden)
	statusResp := alice.Do(http.MethodGet, "/v1/server/status", nil).Want(http.StatusOK)
	if got := statusResp.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("status Cache-Control = %q, want no-store", got)
	}
	var status api.ServerStatusSnapshot
	statusResp.Decode(&status)
	if status.Version == "" || status.StartedAt == "" || len(status.Health) != 5 {
		t.Fatalf("unexpected ServerStatus = %+v", status)
	}
	if status.Health[0].ID != "database" || !status.Health[0].OK {
		t.Fatalf("database health = %+v, want ok=true", status.Health[0])
	}
	if status.Health[1].ID != "storage" || !status.Health[1].OK {
		t.Fatalf("storage health = %+v, want ok=true", status.Health[1])
	}

	// Run pass is refused on both /v1/me/owner-code and /v1/server/status.
	deviceID := "dev_" + uuid.NewString()
	seedConfirmedDevice(t, s.Server, alice.ID, deviceID)
	started, err := s.Database.StartRun(context.Background(), alice.ID, db.StartRunInput{
		ID:        "run_owner_status_" + alice.ID[:8],
		Kind:      "agent",
		SessionID: "chat_owner_status",
		DeviceID:  deviceID, Given: permit.Open(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runClient := s.Anonymous()
	runClient.Key = nil
	runClient.Bearer = started.Pass.Token
	if got := runClient.Do(http.MethodGet, "/v1/server/status", nil); got.Want(http.StatusForbidden).Map()["code"] != "run_pass_forbidden" {
		t.Fatalf("run pass /server/status = %s", got.Body.String())
	}
	if got := runClient.Do(http.MethodPost, "/v1/me/owner-code", map[string]string{"code": "ABCD-EFGH-JKLM-NPQR"}); got.Want(http.StatusForbidden).Map()["code"] != "run_pass_forbidden" {
		t.Fatalf("run pass /me/owner-code = %s", got.Body.String())
	}
}

func TestCapabilitiesAndRegisterWhenGoogleDisabled(t *testing.T) {
	testkit.ApplySettings(t)
	t.Setenv("MISTY_ENVIRONMENT", "development")
	t.Setenv("MISTY_OWNER_EMAIL", "owner-no-google@example.com")
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")

	server, err := CreateServerWithStore(api.NewMemoryLibraryObjectStore())
	if err != nil {
		t.Fatalf("CreateServerWithStore() without Google = %v", err)
	}
	if err := server.MountHandlers(); err != nil {
		t.Fatalf("MountHandlers() without Google = %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/auth/google", nil)
	server.Router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("GET /v1/auth/google without Google = %d %s", rec.Code, rec.Body.String())
	}

	s := apitest.Start(t)
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	seed := s.Person("seed")
	ownerEmail := "owner_nogoogle_" + strings.ToLower(seed.Username) + "@example.com"
	t.Setenv("MISTY_OWNER_EMAIL", ownerEmail)
	clearServerOwnerTables(t, s.Database)
	t.Cleanup(func() { clearServerOwnerTables(t, s.Database) })

	noGoogle, err := api.NewGoogleSignInService(s.Database)
	if err != nil {
		t.Fatalf("NewGoogleSignInService() without Google = %v", err)
	}
	capRec := httptest.NewRecorder()
	api.ServerCapabilities(s.Database, noGoogle).ServeHTTP(capRec, httptest.NewRequest(http.MethodGet, "/v1/server/capabilities", nil))
	if capRec.Code != http.StatusOK || !strings.Contains(capRec.Body.String(), `"google_sign_in":false`) || !strings.Contains(capRec.Body.String(), `"has_owner":false`) {
		t.Fatalf("capabilities without Google = %d %s", capRec.Code, capRec.Body.String())
	}

	key := testkit.NewProofKey()
	regBody := `{"username":"ng_` + strings.ToLower(seed.Username) + `","email":"` + ownerEmail + `","password":"correct horse!"}`
	regReq := httptest.NewRequest(http.MethodPost, "/v1/register", strings.NewReader(regBody))
	regReq.Header.Set("Content-Type", "application/json")
	regReq.Header.Set("DPoP", key.Proof(http.MethodPost, "/v1/register", ""))
	regRec := httptest.NewRecorder()
	api.RegisterWithGoogle(s.Database, noGoogle).ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register MISTY_OWNER_EMAIL without Google = %d %s, want 201", regRec.Code, regRec.Body.String())
	}
}
