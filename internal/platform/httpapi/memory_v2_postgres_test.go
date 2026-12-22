package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func newMemoryV2TestRouter(t *testing.T, database *db.Database) http.Handler {
	t.Helper()
	r := chi.NewRouter()
	r.Use(accounts.SessionMiddleware)
	spaces, err := NewSpacesService(database, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x24}, 32)))
	if err != nil {
		t.Fatal(err)
	}

	r.Put("/v1/me/device-keys", PutDeviceKey(database))
	r.Put("/v1/me/encrypted-blobs", PutEncryptedBlob(database))
	r.Get("/v1/me/memory", ListOwnerMemory(database))
	r.Post("/v1/me/memory", CreateOwnerMemory(database))
	r.Patch("/v1/me/memory/{memoryID}", UpdateOwnerMemory(database))
	r.Delete("/v1/me/memory/{memoryID}", DeleteOwnerMemory(database))

	r.Get("/v1/spaces/{spaceID}/memory-publications", spaces.SpaceMemoryPublications())
	r.Post("/v1/spaces/{spaceID}/memory-publications", spaces.SpaceMemoryPublications())
	r.Patch("/v1/spaces/{spaceID}/memory-publications/{pubID}", spaces.SpaceMemoryPublication())
	r.Delete("/v1/spaces/{spaceID}/memory-publications/{pubID}", spaces.SpaceMemoryPublication())
	return r
}

func TestMemoryV2HTTPRoutesT25ThroughT28(t *testing.T) {
	database := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := database.CreateUserWithUsername("alex_http_m", "alex_http_m@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	jo, err := database.CreateUserWithUsername("jo_http_m", "jo_http_m@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := database.CreateUserWithUsername("sam_http_m", "sam_http_m@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	alexSess := mintBoundSession(t, database, alex.ID)
	joSess := mintBoundSession(t, database, jo.ID)
	samSess := mintBoundSession(t, database, sam.ID)
	router := newMemoryV2TestRouter(t, database)

	const devAlex = "dev_alex_http_m"
	const devSam = "dev_sam_http_m"
	for _, pair := range []struct {
		sess testkit.BoundSession
		dev  string
	}{{alexSess, devAlex}, {samSess, devSam}} {
		rec := doOwnerJSON(t, router, pair.sess, "", http.MethodPut, "/v1/me/device-keys", map[string]any{
			"device_id":       pair.dev,
			"public_key_jwk":  map[string]string{"kty": "EC", "crv": "P-256"},
			"key_fingerprint": "fp_" + pair.dev,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT /v1/me/device-keys = %d (%s)", rec.Code, rec.Body.String())
		}
	}

	// Upload private memory encrypted blob for Alex.
	rec := doOwnerJSON(t, router, alexSess, devAlex, http.MethodPut, "/v1/me/encrypted-blobs", map[string]any{
		"id":                "blob_http_m1",
		"kind":              "memory",
		"object_id":         "omem_http_1",
		"expected_revision": 0,
		"ciphertext":        base64.StdEncoding.EncodeToString([]byte("ciphertext-payload")),
		"wrapped_keys_json": map[string]string{devAlex: "wk1"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /v1/me/encrypted-blobs = %d (%s)", rec.Code, rec.Body.String())
	}

	// T25 + T28: Create private memory + idempotent duplicate source_ref import.
	rec = doOwnerJSON(t, router, alexSess, devAlex, http.MethodPost, "/v1/me/memory", map[string]any{
		"blob_id":    "blob_http_m1",
		"source_ref": "workspace:ws1:notes.md",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/me/memory = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	var created db.OwnerMemoryItem
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	rec = doOwnerJSON(t, router, alexSess, devAlex, http.MethodPost, "/v1/me/memory", map[string]any{
		"blob_id":    "blob_http_m1",
		"source_ref": "workspace:ws1:notes.md",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate POST /v1/me/memory = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var deduped db.OwnerMemoryItem
	if err := json.Unmarshal(rec.Body.Bytes(), &deduped); err != nil || deduped.ID != created.ID {
		t.Fatalf("deduped = %+v, want %s", deduped, created.ID)
	}

	// Sam sees 0 private memory items.
	rec = doOwnerJSON(t, router, samSess, devSam, http.MethodGet, "/v1/me/memory", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Sam GET /v1/me/memory = %d", rec.Code)
	}
	var samResp struct {
		Items []db.OwnerMemoryItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &samResp); err != nil || len(samResp.Items) != 0 {
		t.Fatalf("Sam private memory = %s, want empty", rec.Body.String())
	}

	// Soft-delete Alex's private memory item.
	rec = doOwnerJSON(t, router, alexSess, devAlex, http.MethodDelete, "/v1/me/memory/"+created.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/me/memory/{id} = %d (%s)", rec.Code, rec.Body.String())
	}

	// T26 & T27: Space memory publications.
	space, err := database.TestingCreateSpace(ctx, alex.ID, "Eng Space")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := database.TestingInviteToSpace(ctx, alex.ID, space.ID, jo.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RespondToSpaceInvite(ctx, jo.ID, invite.ID, true); err != nil {
		t.Fatal(err)
	}

	basePath := "/v1/spaces/" + space.ID + "/memory-publications"
	rec = doOwnerJSON(t, router, alexSess, "", http.MethodPost, basePath, map[string]any{
		"title":      "Release color",
		"body":       "Release color is teal",
		"source_ref": "decision:color-1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST space publication = %d (%s)", rec.Code, rec.Body.String())
	}
	var pub1 db.SpaceMemoryPublication
	if err := json.Unmarshal(rec.Body.Bytes(), &pub1); err != nil {
		t.Fatal(err)
	}

	// Jo searches and sees teal.
	rec = doOwnerJSON(t, router, joSess, "", http.MethodGet, basePath+"?q=teal", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Jo GET publications = %d (%s)", rec.Code, rec.Body.String())
	}
	var pubResp struct {
		Publications []db.SpaceMemoryPublication `json:"publications"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pubResp); err != nil || len(pubResp.Publications) != 1 {
		t.Fatalf("Jo teal publications = %s", rec.Body.String())
	}

	// Outsider Sam is denied.
	rec = doOwnerJSON(t, router, samSess, "", http.MethodGet, basePath, nil)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
		t.Fatalf("outsider GET publications = %d, want 403 or 404", rec.Code)
	}

	// Supersede teal -> amber.
	rec = doOwnerJSON(t, router, alexSess, "", http.MethodPatch, basePath+"/"+pub1.ID, map[string]any{
		"body":      "Release color is amber",
		"supersede": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH supersede = %d (%s)", rec.Code, rec.Body.String())
	}
	var pub2 db.SpaceMemoryPublication
	if err := json.Unmarshal(rec.Body.Bytes(), &pub2); err != nil || pub2.ID == pub1.ID {
		t.Fatalf("superseded pub2 = %+v", pub2)
	}

	rec = doOwnerJSON(t, router, joSess, "", http.MethodGet, basePath+"?q=teal", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &pubResp); err != nil || len(pubResp.Publications) != 0 {
		t.Fatalf("teal should be superseded, got %s", rec.Body.String())
	}

	// Withdraw pub2.
	rec = doOwnerJSON(t, router, alexSess, "", http.MethodDelete, basePath+"/"+pub2.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE withdraw = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doOwnerJSON(t, router, joSess, "", http.MethodGet, basePath, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &pubResp); err != nil || len(pubResp.Publications) != 0 {
		t.Fatalf("withdrawn pub should be excluded, got %s", rec.Body.String())
	}
}
