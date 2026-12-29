package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func newDeviceKey(t *testing.T) (string, json.RawMessage) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := json.Marshal(security.PublicJWK(&key.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	return security.Thumbprint(&key.PublicKey), jwk
}

func TestDeviceGatePasswordReauthAndBotMemoryRestrictions(t *testing.T) {
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	database := testkit.OpenDatabase(t)
	ctx := t.Context()

	user, err := database.CreateUserWithUsername("m23_http", "m23_http@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	space, err := database.TestingCreateSpace(ctx, user.ID, "Shared Work")
	if err != nil {
		t.Fatal(err)
	}

	dev1ID := "dev_10000001-0000-4000-8000-000000000000"
	dev2ID := "dev_10000002-0000-4000-8000-000000000000"
	k1JKT, k1JWK := newDeviceKey(t)
	k2JKT, k2JWK := newDeviceKey(t)

	mintBoundSession(t, database, user.ID)
	s1 := testkit.NewDeviceSession(t, database, user.ID, "Mac 1", dev1ID)
	if _, err := database.EvaluateLoginDeviceTrust(ctx, user.ID, security.HashToken(s1.SID), db.DeviceKeyPairInput{
		DeviceID: dev1ID, Name: "Mac 1", Platform: "macos", UserPresentJKT: k1JKT, UserPresentJWK: k1JWK,
	}); err != nil {
		t.Fatal(err)
	}

	// Second device gets an unconfirmed session.
	s2 := testkit.NewDeviceSession(t, database, user.ID, "Mac 2", dev2ID)
	trust2, err := database.EvaluateLoginDeviceTrust(ctx, user.ID, security.HashToken(s2.SID), db.DeviceKeyPairInput{
		DeviceID: dev2ID, Name: "Mac 2", Platform: "macos", UserPresentJKT: k2JKT, UserPresentJWK: k2JWK,
	})
	if err != nil || trust2.Confirmed {
		t.Fatalf("second device trust = (%+v, %v)", trust2, err)
	}

	rt := NewRealtimeService(database, "")
	r := chi.NewRouter()
	r.Use(accounts.SessionMiddleware)
	r.Use(RunPassMiddleware(database))
	r.Get("/v1/me/devices", ListDevices(database, rt))
	r.Delete("/v1/me/devices/{deviceID}", DeleteAccountDevice(database, rt))
	r.Post("/v1/me/second-factor", StartSecondFactor(database))
	r.Get("/v1/me/device-confirmations/current", GetCurrentDeviceConfirmation(database))
	r.Post("/v1/me/device-confirmations/current", GetCurrentDeviceConfirmation(database))
	r.Get("/v1/me/recovery", ListAccountRecoveries(database))
	r.Get("/v1/me/runs/document", RunDocument(database))
	r.Post("/v1/me/memory-files", WriteMemoryFile(database))
	r.Put("/v1/me/memory-files/{fileID}/public", SetMemoryFilePublic(database))
	r.Post("/v1/me/memory-files/{fileID}/check", CheckMemoryFile(database))
	r.Delete("/v1/me/memory-files/trash", EmptyMemoryTrash(database))

	// Unconfirmed device is blocked with 403 device_confirmation_required on /v1/me/devices.
	rec := doOwnerJSON(t, r, s2, dev2ID, http.MethodGet, "/v1/me/devices", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unconfirmed GET /v1/me/devices = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	// Allowed unconfirmed paths succeed.
	rec = doOwnerJSON(t, r, s2, dev2ID, http.MethodGet, "/v1/me/device-confirmations/current", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unconfirmed GET /v1/me/device-confirmations/current = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	rec = doOwnerJSON(t, r, s2, dev2ID, http.MethodGet, "/v1/me/recovery", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unconfirmed GET /v1/me/recovery = %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// A confirmed device adds the key it lacks without asking anyone, and can't swap one it has.
	bgJKT, bgJWK := newDeviceKey(t)
	ownKeys := map[string]any{
		"device_id": dev1ID, "name": "Mac 1", "platform": "macos",
		"user_present_jkt": k1JKT, "user_present_jwk": json.RawMessage(k1JWK),
		"background_jkt": bgJKT, "background_jwk": json.RawMessage(bgJWK),
	}
	rec = doOwnerJSON(t, r, s1, dev1ID, http.MethodPost, "/v1/me/device-confirmations/current", ownKeys)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"confirmed":true`) {
		t.Fatalf("confirmed device registering keys = %d (%s), want 200 confirmed", rec.Code, rec.Body.String())
	}
	devices, err := database.AccountDevices(ctx, user.ID)
	if err != nil || len(devices) != 1 || devices[0].BackgroundJKT != bgJKT || devices[0].UserPresentJKT != k1JKT {
		t.Fatalf("devices after registering keys = (%+v, %v)", devices, err)
	}
	otherJKT, otherJWK := newDeviceKey(t)
	ownKeys["user_present_jkt"], ownKeys["user_present_jwk"] = otherJKT, json.RawMessage(otherJWK)
	rec = doOwnerJSON(t, r, s1, dev1ID, http.MethodPost, "/v1/me/device-confirmations/current", ownKeys)
	if rec.Code != http.StatusConflict {
		t.Fatalf("confirmed device swapping a key = %d (%s), want 409", rec.Code, rec.Body.String())
	}

	// StartSecondFactor & DeleteAccountDevice require password re-entry.
	rec = doOwnerJSON(t, r, s1, dev1ID, http.MethodPost, "/v1/me/second-factor", map[string]any{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("StartSecondFactor without password = %d, want 401", rec.Code)
	}
	rec = doOwnerJSON(t, r, s1, dev1ID, http.MethodDelete, "/v1/me/devices/"+dev1ID, map[string]any{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("DeleteAccountDevice without password = %d, want 401", rec.Code)
	}

	// Issue a valid Bot run pass and verify Bot restrictions on Memory HTTP endpoints.
	if _, err := database.Conn.ExecContext(ctx, `
		INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,signed_by_device_id)
		VALUES('bot_mem_1','srv_test',$1,'MemBot','thr_mem',$2)
	`, user.ID, dev1ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Conn.ExecContext(ctx, `
		INSERT INTO owner_bot_jobs(id,owner_user_id,bot_id,session_id,device_id,state)
		VALUES('job_mem_1',$1,'bot_mem_1','sess_mem',$2,'running')
	`, user.ID, dev1ID); err != nil {
		t.Fatal(err)
	}
	issued, err := database.IssueRunPass(ctx, user.ID, db.IssueRunPassInput{
		BotID: "bot_mem_1", JobID: "job_mem_1", DeviceID: dev1ID,
		AllowedSpaceIDs: []string{space.ID}, TTL: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}

	callAsBot := func(method, path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		var bodyBytes []byte
		if payload != nil {
			bodyBytes, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, "http://example.test"+path, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+issued.Token)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}

	// Bot must read the memory permission document before writing a memory file.
	earlyWrite := callAsBot(http.MethodPost, "/v1/me/memory-files", map[string]any{
		"space_id": space.ID, "path": "bot-notes.md", "content": "Bot summary notes",
	})
	if earlyWrite.Code != http.StatusPreconditionRequired {
		t.Fatalf("bot POST memory file before reading document = %d (%s), want 428", earlyWrite.Code, earlyWrite.Body.String())
	}
	if docResp := callAsBot(http.MethodGet, "/v1/me/runs/document?page=memory", nil); docResp.Code != http.StatusOK {
		t.Fatalf("bot GET memory document = %d (%s), want 200", docResp.Code, docResp.Body.String())
	}

	// Bot can write a private memory file (always writer_kind='bot', origin='agent', is_public=false).
	botWrite := callAsBot(http.MethodPost, "/v1/me/memory-files", map[string]any{
		"space_id": space.ID, "path": "bot-notes.md", "content": "Bot summary notes",
	})
	if botWrite.Code != http.StatusCreated {
		t.Fatalf("bot POST memory file = %d (%s), want 201", botWrite.Code, botWrite.Body.String())
	}
	var created db.MemoryFile
	if err := json.Unmarshal(botWrite.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.IsPublic || created.LastWriterKind != "bot" || created.Origin != "agent" {
		t.Fatalf("bot created file = %+v", created)
	}

	// Bot is hard-rejected on publish, check, and empty trash.
	if rr := callAsBot(http.MethodPut, "/v1/me/memory-files/"+created.ID+"/public", map[string]any{
		"is_public": true, "expected_version": created.Version,
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("bot publish memory = %d (%s), want 403", rr.Code, rr.Body.String())
	}
	if rr := callAsBot(http.MethodPost, "/v1/me/memory-files/"+created.ID+"/check", map[string]any{
		"expected_version": created.Version,
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("bot check memory = %d (%s), want 403", rr.Code, rr.Body.String())
	}
	if rr := callAsBot(http.MethodDelete, "/v1/me/memory-files/trash", map[string]any{}); rr.Code != http.StatusForbidden {
		t.Fatalf("bot empty trash = %d (%s), want 403", rr.Code, rr.Body.String())
	}
}
