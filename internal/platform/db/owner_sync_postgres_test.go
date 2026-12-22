package db_test

import (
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
