package db_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestOwnerSyncTwoAccountAndTwoServerIsolation(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_iso", "alex_iso@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := d.CreateUserWithUsername("sam_iso", "sam_iso@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	if err := d.SetServerIDForTesting(ctx, "srv_fixture_1"); err != nil {
		t.Fatal(err)
	}
	sid, err := d.GetOrInitServerID(ctx)
	if err != nil || sid != "srv_fixture_1" {
		t.Fatalf("GetOrInitServerID = (%q, %v), want srv_fixture_1", sid, err)
	}

	wsA, err := d.UpsertOwnerWorkspace(ctx, alex.ID, db.PutOwnerWorkspaceInput{
		ID:           "ws_orbit_a",
		DeviceID:     "dev_a",
		Name:         "Orbit",
		MetadataJSON: json.RawMessage(`{"marker":"ORBIT-A"}`),
	})
	if err != nil || wsA.Revision != 1 || wsA.ServerID != "srv_fixture_1" {
		t.Fatalf("UpsertOwnerWorkspace(ws_orbit_a) = (%+v, %v)", wsA, err)
	}
	wsB, err := d.UpsertOwnerWorkspace(ctx, alex.ID, db.PutOwnerWorkspaceInput{
		ID:           "ws_orbit_b",
		DeviceID:     "dev_b",
		Name:         "Orbit",
		MetadataJSON: json.RawMessage(`{"marker":"ORBIT-B"}`),
	})
	if err != nil || wsB.Revision != 1 {
		t.Fatalf("UpsertOwnerWorkspace(ws_orbit_b) = (%+v, %v)", wsB, err)
	}

	// Account isolation: Sam sees 0 workspaces and cannot overwrite Alex's workspace.
	samWorkspaces, err := d.ListOwnerWorkspaces(ctx, sam.ID)
	if err != nil || len(samWorkspaces) != 0 {
		t.Fatalf("Sam ListOwnerWorkspaces = (%d, %v), want 0", len(samWorkspaces), err)
	}
	if _, err := d.UpsertOwnerWorkspace(ctx, sam.ID, db.PutOwnerWorkspaceInput{
		ID:               "ws_orbit_a",
		DeviceID:         "dev_s",
		Name:             "Hijack",
		ExpectedRevision: 1,
	}); !errors.Is(err, db.ErrOwnerSyncForbidden) {
		t.Fatalf("Sam overwrite workspace err = %v, want ErrOwnerSyncForbidden", err)
	}

	// Immutable owner_user_id enforced at database trigger level.
	err = d.WithRLSContext(ctx, db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE owner_workspaces SET owner_user_id = $1 WHERE id = $2`, sam.ID, "ws_orbit_a")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("expected immutable owner_user_id trigger error, got %v", err)
	}

	// Two-server isolation: switching server_id isolates server S1 data from server S2.
	if err := d.SetServerIDForTesting(ctx, "srv_fixture_2"); err != nil {
		t.Fatal(err)
	}
	s2Workspaces, err := d.ListOwnerWorkspaces(ctx, alex.ID)
	if err != nil || len(s2Workspaces) != 0 {
		t.Fatalf("S2 ListOwnerWorkspaces = (%d, %v), want 0", len(s2Workspaces), err)
	}
}

func TestOwnerSyncConflictsIdempotencyAndOrderedRunEvents(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_run", "alex_run@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetServerIDForTesting(ctx, "srv_fixture_1"); err != nil {
		t.Fatal(err)
	}

	ws, err := d.UpsertOwnerWorkspace(ctx, alex.ID, db.PutOwnerWorkspaceInput{
		ID:       "ws_orbit_a",
		DeviceID: "dev_a",
		Name:     "Orbit",
	})
	if err != nil || ws.Revision != 1 {
		t.Fatalf("create workspace: (%+v, %v)", ws, err)
	}
	ws2, err := d.UpsertOwnerWorkspace(ctx, alex.ID, db.PutOwnerWorkspaceInput{
		ID:               "ws_orbit_a",
		DeviceID:         "dev_a",
		Name:             "Orbit Updated",
		ExpectedRevision: 1,
	})
	if err != nil || ws2.Revision != 2 {
		t.Fatalf("update workspace: (%+v, %v)", ws2, err)
	}
	cur, err := d.UpsertOwnerWorkspace(ctx, alex.ID, db.PutOwnerWorkspaceInput{
		ID:               "ws_orbit_a",
		DeviceID:         "dev_a",
		Name:             "Stale Write",
		ExpectedRevision: 1,
	})
	if !errors.Is(err, db.ErrOwnerSyncConflict) || cur == nil || cur.Revision != 2 {
		t.Fatalf("stale workspace write = (%+v, %v), want ErrOwnerSyncConflict with rev 2", cur, err)
	}

	sess, err := d.UpsertOwnerAgentSession(ctx, alex.ID, db.PutOwnerAgentSessionInput{
		ID:          "sess_orbit_a",
		WorkspaceID: "ws_orbit_a",
		DeviceID:    "dev_a",
		EngineID:    "claude",
		Title:       "Inspect Orbit host marker",
	})
	if err != nil || sess.Revision != 1 {
		t.Fatalf("create session: (%+v, %v)", sess, err)
	}

	run, created, err := d.CreateOrReplayOwnerRun(ctx, alex.ID, db.CreateOwnerRunInput{
		ID:          "run_fixture_1",
		RequestID:   "req_fixture_1",
		RequestHash: "sha256:aaa111",
		SessionID:   "sess_orbit_a",
		WorkspaceID: "ws_orbit_a",
		DeviceID:    "dev_a",
		ActorKind:   "human",
	})
	if err != nil || !created || run.ID != "run_fixture_1" {
		t.Fatalf("create run = (%+v, %v, %v)", run, created, err)
	}

	replayed, created, err := d.CreateOrReplayOwnerRun(ctx, alex.ID, db.CreateOwnerRunInput{
		RequestID:   "req_fixture_1",
		RequestHash: "sha256:aaa111",
		SessionID:   "sess_orbit_a",
		WorkspaceID: "ws_orbit_a",
		DeviceID:    "dev_a",
	})
	if err != nil || created || replayed.ID != "run_fixture_1" {
		t.Fatalf("replay run = (%+v, %v, %v)", replayed, created, err)
	}

	if _, _, err := d.CreateOrReplayOwnerRun(ctx, alex.ID, db.CreateOwnerRunInput{
		RequestID:   "req_fixture_1",
		RequestHash: "sha256:different",
		SessionID:   "sess_orbit_a",
		WorkspaceID: "ws_orbit_a",
		DeviceID:    "dev_a",
	}); !errors.Is(err, db.ErrOwnerSyncConflict) {
		t.Fatalf("conflicting request_id reuse err = %v, want ErrOwnerSyncConflict", err)
	}

	inserted, err := d.AppendOwnerRunEvents(ctx, alex.ID, "run_fixture_1", []db.AppendOwnerRunEventInput{
		{Seq: 1, Kind: "accepted", PayloadJSON: json.RawMessage(`{"request_id":"req_fixture_1"}`)},
		{Seq: 2, Kind: "running", PayloadJSON: json.RawMessage(`{"provider":"claude"}`)},
		{Seq: 3, Kind: "tool_call", PayloadJSON: json.RawMessage(`{"tool":"read_file"}`)},
		{Seq: 4, Kind: "approval_request", PayloadJSON: json.RawMessage(`{"approval_id":"apr_1"}`)},
		{Seq: 5, Kind: "approval_decision", PayloadJSON: json.RawMessage(`{"decision":"allow_once"}`)},
		{Seq: 5, Kind: "approval_decision", PayloadJSON: json.RawMessage(`{"decision":"allow_once"}`)},
		{Seq: 6, Kind: "completed", PayloadJSON: json.RawMessage(`{"files_changed":0}`)},
	})
	if err != nil || inserted != 6 {
		t.Fatalf("AppendOwnerRunEvents = (%d, %v), want (6, nil)", inserted, err)
	}

	allEvents, err := d.ListOwnerRunEvents(ctx, alex.ID, "run_fixture_1", 0, 50)
	if err != nil || len(allEvents) != 6 {
		t.Fatalf("ListOwnerRunEvents(0) = (%d, %v), want 6", len(allEvents), err)
	}
	after3, err := d.ListOwnerRunEvents(ctx, alex.ID, "run_fixture_1", 3, 50)
	if err != nil || len(after3) != 3 || after3[0].Seq != 4 || after3[2].Seq != 6 {
		t.Fatalf("ListOwnerRunEvents(3) = (%+v, %v), want seqs 4..6", after3, err)
	}
}

func TestPersonalVaultEncryptionRevocationAndZeroPlaintextLeakage(t *testing.T) {
	d := testkit.OpenDatabase(t)
	ctx := t.Context()

	alex, err := d.CreateUserWithUsername("alex_vault", "alex_vault@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	sam, err := d.CreateUserWithUsername("sam_vault", "sam_vault@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	const devA = "dev_11111111-1111-1111-1111-111111111111"
	const devB = "dev_22222222-2222-2222-2222-222222222222"
	const secretMarker = "TOP_SECRET_PERSONAL_MARKER_9941"

	if _, err := d.UpsertAccountDeviceKey(ctx, alex.ID, db.PutDeviceKeyInput{
		DeviceID:       devA,
		PublicKeyJWK:   json.RawMessage(`{"kty":"EC","crv":"P-256","x":"aaa","y":"bbb"}`),
		KeyFingerprint: "fp_dev_a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpsertAccountDeviceKey(ctx, alex.ID, db.PutDeviceKeyInput{
		DeviceID:           devB,
		PublicKeyJWK:       json.RawMessage(`{"kty":"EC","crv":"P-256","x":"ccc","y":"ddd"}`),
		KeyFingerprint:     "fp_dev_b",
		EnrolledByDeviceID: devA,
	}); err != nil {
		t.Fatal(err)
	}

	// Recovery bundle round-trip.
	bundle, err := d.PutAccountRecoveryBundle(ctx, alex.ID, db.PutRecoveryBundleInput{
		Version:              1,
		WrappedKeyCiphertext: []byte("opaque-wrapped-recovery-key"),
		KDFParams:            json.RawMessage(`{"alg":"argon2id","m":65536,"t":3,"p":1}`),
	})
	if err != nil || bundle.Version != 1 {
		t.Fatalf("PutAccountRecoveryBundle = (%+v, %v)", bundle, err)
	}
	gotBundle, err := d.GetAccountRecoveryBundle(ctx, alex.ID)
	if err != nil || !bytes.Equal(gotBundle.WrappedKeyCiphertext, []byte("opaque-wrapped-recovery-key")) {
		t.Fatalf("GetAccountRecoveryBundle = (%+v, %v)", gotBundle, err)
	}

	// Client-side AES-256-GCM encryption of the secret marker.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	ciphertext := gcm.Seal(nonce, nonce, []byte(secretMarker), nil)

	blob, err := d.PutEncryptedPersonalBlob(ctx, alex.ID, devA, db.PutEncryptedBlobInput{
		ID:              "blob_msg_1",
		Kind:            "message",
		ObjectID:        "sess_orbit_a",
		AADMetadata:     json.RawMessage(`{"schema":"v1"}`),
		Ciphertext:      ciphertext,
		WrappedKeysJSON: json.RawMessage(`{"dev_a":"wrapped_a","dev_b":"wrapped_b"}`),
	})
	if err != nil || blob.Revision != 1 {
		t.Fatalf("PutEncryptedPersonalBlob = (%+v, %v)", blob, err)
	}

	// Enrolled second device reads and decrypts.
	readByB, err := d.GetEncryptedPersonalBlob(ctx, alex.ID, devB, "blob_msg_1")
	if err != nil {
		t.Fatalf("devB GetEncryptedPersonalBlob failed: %v", err)
	}
	plaintext, err := gcm.Open(nil, readByB.Ciphertext[:gcm.NonceSize()], readByB.Ciphertext[gcm.NonceSize():], nil)
	if err != nil || string(plaintext) != secretMarker {
		t.Fatalf("decrypted = (%q, %v), want %q", string(plaintext), err, secretMarker)
	}

	// Zero plaintext marker leakage in stored ciphertext, metadata, or work sync.
	if bytes.Contains(readByB.Ciphertext, []byte(secretMarker)) ||
		bytes.Contains(readByB.AADMetadata, []byte(secretMarker)) ||
		bytes.Contains(readByB.WrappedKeysJSON, []byte(secretMarker)) {
		t.Fatal("plaintext marker leaked into stored vault fields")
	}

	// Another user cannot read Alex's blob.
	if _, err := d.GetEncryptedPersonalBlob(ctx, sam.ID, devB, "blob_msg_1"); !errors.Is(err, db.ErrDeviceKeyRequired) {
		t.Fatalf("Sam read blob err = %v, want ErrDeviceKeyRequired", err)
	}

	// Revoking devB immediately blocks reads for devB while devA retains access.
	revoked, err := d.RevokeAccountDeviceKey(ctx, alex.ID, devB)
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("RevokeAccountDeviceKey = (%+v, %v)", revoked, err)
	}
	if _, err := d.GetEncryptedPersonalBlob(ctx, alex.ID, devB, "blob_msg_1"); !errors.Is(err, db.ErrDeviceKeyRevoked) {
		t.Fatalf("revoked devB read err = %v, want ErrDeviceKeyRevoked", err)
	}
	if _, err := d.GetEncryptedPersonalBlob(ctx, alex.ID, devA, "blob_msg_1"); err != nil {
		t.Fatalf("active devA read failed after devB revoke: %v", err)
	}

	// RemoveAccountDevice hooks account_device_keys.revoked_at as well.
	if _, err := d.HelloAccountDevice(ctx, alex.ID, "", db.AccountDevice{
		ID:       devA,
		Name:     "Alex MacBook",
		Platform: "macos",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RemoveAccountDevice(ctx, alex.ID, devA); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetEncryptedPersonalBlob(ctx, alex.ID, devA, "blob_msg_1"); !errors.Is(err, db.ErrDeviceKeyRevoked) {
		t.Fatalf("removed devA read err = %v, want ErrDeviceKeyRevoked", err)
	}
}
