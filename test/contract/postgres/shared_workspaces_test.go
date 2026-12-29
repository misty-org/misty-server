package db

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

const (
	sharedPhoneDevice = "dev_00000000-0000-4000-8000-000000000011"
	sharedLinuxDevice = "dev_00000000-0000-4000-8000-000000000012"
)

func (f rolesFixture) confirmPlatformDevice(t *testing.T, of *User, deviceID, name, platform string) {
	t.Helper()
	if _, err := f.database.Conn.Exec(`INSERT INTO account_devices(user_id,device_id,name,platform,confirmed_at,last_seen_at)
		VALUES($1,$2,$3,$4,now(),now())`, of.ID, deviceID, name, platform); err != nil {
		t.Fatal(err)
	}
}

func (f rolesFixture) setHostOnline(t *testing.T, connID string, of *User, deviceID string) {
	t.Helper()
	if _, err := f.database.Conn.Exec(`INSERT INTO device_presence(connection_id,instance_id,user_id,device_id,role)
		VALUES($1,'inst_test',$2,$3,'host')`, connID, of.ID, deviceID); err != nil {
		t.Fatal(err)
	}
}

func memberOf(ws *SharedWorkspace, userID string) *SharedMember {
	for i := range ws.Members {
		if ws.Members[i].UserID == userID {
			return &ws.Members[i]
		}
	}
	return nil
}

func TestSharedWorkspaceCreateJoinChecklistSetupBumpAndCascade(t *testing.T) {
	f := newRolesFixture(t, "sw-lifecycle")
	outsider := newPeople(t, f.database, "sw_out", 1)[0]
	f.confirmDevice(t, f.owner, memoryDevice)
	f.confirmPlatformDevice(t, f.owner, sharedPhoneDevice, "iPhone", "ios")
	f.confirmDevice(t, f.crew, otherDevice)
	f.confirmDevice(t, f.rest, sharedLinuxDevice)

	in := NewSharedWorkspace{
		ID:         "sw_life_1",
		Name:       "Core Repo",
		RepoURL:    "https://github.com/acme/core.git",
		BaseBranch: "main",
		Branch:     "misty/shared/core-work",
		Setup:      []SharedStep{{Argv: []string{"npm", "ci"}}},
		EngineID:   "claude",
	}
	if _, err := f.database.CreateSharedWorkspace(f.ctx, outsider.ID, f.space.ID, in); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("outsider CreateSharedWorkspace = %v, want ErrSpaceNotFound", err)
	}
	ws, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, in)
	if err != nil || ws.ID != in.ID || ws.SetupVersion != 1 || ws.State != "active" {
		t.Fatalf("CreateSharedWorkspace = %+v, %v", ws, err)
	}
	// Idempotent retry by creator returns same workspace.
	again, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, in)
	if err != nil || again.ID != ws.ID {
		t.Fatalf("idempotent CreateSharedWorkspace = %+v, %v", again, err)
	}
	if _, err := f.database.SharedWorkspace(f.ctx, outsider.ID, f.space.ID, ws.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("outsider SharedWorkspace = %v, want ErrSpaceNotFound", err)
	}

	// Phone cannot be chosen as the host computer.
	if _, err := f.database.JoinShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, sharedPhoneDevice, SharedProgress{
		DeviceID: sharedPhoneDevice, ProjectReady: true, SetupVersion: 1, AgentReady: true,
	}); !errors.Is(err, ErrDeviceNotConfirmed) {
		t.Fatalf("joining with phone as host = %v, want ErrDeviceNotConfirmed", err)
	}

	// Phone CAN pick the confirmed Mac, but cannot mark project/setup/agent ready on its behalf.
	ws, err = f.database.JoinShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, sharedPhoneDevice, SharedProgress{
		DeviceID: memoryDevice, ProjectReady: true, SetupVersion: 1, AgentReady: true,
	})
	if err != nil {
		t.Fatalf("phone picking Mac = %v", err)
	}
	m := memberOf(ws, f.owner.ID)
	if m == nil || m.DeviceID != memoryDevice || m.ProjectReady || m.SetupVersion != 0 || m.AgentReady || m.Ready {
		t.Fatalf("member after phone pick = %+v, want all readiness false", m)
	}
	if _, err := f.database.StartSharedChat(f.ctx, f.owner.ID, f.space.ID, ws.ID, "sc_early", "Early"); !errors.Is(err, ErrSharedNotReady) {
		t.Fatalf("StartSharedChat before ready = %v, want ErrSharedNotReady", err)
	}

	// Chosen computer completes checklist -> Ready becomes true.
	ws, err = f.database.JoinShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice, SharedProgress{
		DeviceID: memoryDevice, ProjectReady: true, SetupVersion: 1, AgentReady: true,
	})
	if err != nil {
		t.Fatalf("Mac finishing checklist = %v", err)
	}
	if m := memberOf(ws, f.owner.ID); m == nil || !m.Ready || m.SetupVersion != 1 {
		t.Fatalf("member after Mac checklist = %+v, want ready", m)
	}
	if _, err := f.database.JoinShared(f.ctx, f.rest.ID, f.space.ID, ws.ID, sharedLinuxDevice, SharedProgress{
		DeviceID: sharedLinuxDevice, ProjectReady: true, SetupVersion: 1, AgentReady: true,
	}); err != nil {
		t.Fatalf("rest join = %v", err)
	}

	// Bumping setup commands increments setup_version and forces every member to re-approve.
	newSetup := []SharedStep{{Argv: []string{"npm", "ci"}}, {Argv: []string{"npm", "run", "build"}}}
	ws, err = f.database.ChangeSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, ws.ID, SharedWorkspaceChange{Setup: &newSetup})
	if err != nil || ws.SetupVersion != 2 {
		t.Fatalf("ChangeSharedWorkspace setup bump = %+v, %v", ws, err)
	}
	if m := memberOf(ws, f.owner.ID); m == nil || m.Ready {
		t.Fatalf("member after setup bump = %+v, want ready=false", m)
	}
	if _, err := f.database.StartSharedChat(f.ctx, f.owner.ID, f.space.ID, ws.ID, "sc_unapproved", "Blocked"); !errors.Is(err, ErrSharedNotReady) {
		t.Fatalf("StartSharedChat after setup bump = %v, want ErrSharedNotReady", err)
	}
	// Re-approving setup_version=2 restores readiness.
	ws, err = f.database.JoinShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice, SharedProgress{
		DeviceID: memoryDevice, ProjectReady: true, SetupVersion: 2, AgentReady: true,
	})
	if err != nil || !memberOf(ws, f.owner.ID).Ready {
		t.Fatalf("member after setup re-approval = %+v, %v", ws, err)
	}

	// Leaving the Space cascades removal from space_shared_members.
	if err := f.database.RemoveSpaceMember(f.ctx, f.owner.ID, f.space.ID, f.rest.ID); err != nil {
		t.Fatalf("RemoveSpaceMember = %v", err)
	}
	ws, err = f.database.SharedWorkspace(f.ctx, f.owner.ID, f.space.ID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if memberOf(ws, f.rest.ID) != nil {
		t.Fatalf("departed member still listed in shared workspace: %+v", ws.Members)
	}
	if _, err := f.database.SharedWorkspace(f.ctx, f.rest.ID, f.space.ID, ws.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("departed member SharedWorkspace = %v, want ErrSpaceNotFound", err)
	}
}

func TestSharedWorkspaceQueueClaimReorderCancelAndLiveUpdates(t *testing.T) {
	f := newRolesFixture(t, "sw-queue")
	f.confirmDevice(t, f.owner, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)

	ws, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, NewSharedWorkspace{
		ID: "sw_q_1", Name: "Queue Repo", RepoURL: "https://github.com/acme/queue.git",
		BaseBranch: "main", Branch: "misty/shared/queue-1", EngineID: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		u *User
		d string
	}{{f.owner, memoryDevice}, {f.crew, otherDevice}} {
		if _, err := f.database.JoinShared(f.ctx, m.u.ID, f.space.ID, ws.ID, m.d, SharedProgress{
			DeviceID: m.d, ProjectReady: true, SetupVersion: 1, AgentReady: true,
		}); err != nil {
			t.Fatal(err)
		}
	}

	chat, err := f.database.StartSharedChat(f.ctx, f.owner.ID, f.space.ID, ws.ID, "sc_q_1", "Feature")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AskShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, "st_1", chat.ID, "Owner turn 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AskShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_2", chat.ID, "Crew turn 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AskShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, "st_3", chat.ID, "Owner turn 3"); err != nil {
		t.Fatal(err)
	}

	// Any ready member can reorder the queue.
	if err := f.database.OrderSharedQueue(f.ctx, f.crew.ID, f.space.ID, ws.ID, []string{"st_2", "st_3", "st_1"}); err != nil {
		t.Fatalf("OrderSharedQueue = %v", err)
	}
	q, err := f.database.SharedQueue(f.ctx, f.owner.ID, f.space.ID, ws.ID)
	if err != nil || len(q) != 3 || !slices.Equal([]string{q[0].ID, q[1].ID, q[2].ID}, []string{"st_2", "st_3", "st_1"}) {
		t.Fatalf("reordered queue = %+v, %v", q, err)
	}

	// Only sender's chosen computer can claim the head turn.
	if got, err := f.database.NextShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice); err != nil || got != nil {
		t.Fatalf("owner claiming crew's head turn = %+v, %v", got, err)
	}
	if got, err := f.database.NextShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, unknownDevice); err != nil || got != nil {
		t.Fatalf("crew wrong device claiming turn = %+v, %v", got, err)
	}
	claimed, err := f.database.NextShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice)
	if err != nil || claimed == nil || claimed.ID != "st_2" || claimed.State != "running" {
		t.Fatalf("crew NextShared = %+v, %v", claimed, err)
	}
	// Only one running turn at a time.
	if got, err := f.database.NextShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice); err != nil || got != nil {
		t.Fatalf("concurrent NextShared while st_2 running = %+v, %v", got, err)
	}

	// Live ShowSharedTurn updates document & broadcasts to all Space members; stale sent is ignored.
	word, live, err := f.database.ShowSharedTurn(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, "st_2", json.RawMessage(`{"step":2}`), 2)
	if err != nil || word.Stop || live == nil || len(live.UserIDs) != 3 {
		t.Fatalf("ShowSharedTurn(2) = %+v, %+v, %v", word, live, err)
	}
	if _, stale, err := f.database.ShowSharedTurn(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, "st_2", json.RawMessage(`{"step":1}`), 1); err != nil || stale != nil {
		t.Fatalf("stale ShowSharedTurn(1) = %+v, %v, want nil live", stale, err)
	}

	// Any ready member can cancel a queued turn and ask a running turn to stop.
	if err := f.database.CancelShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_3"); err != nil {
		t.Fatalf("CancelShared queued = %v", err)
	}
	if err := f.database.CancelShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, "st_2"); err != nil {
		t.Fatalf("CancelShared running = %v", err)
	}
	word, err = f.database.KeepSharedTurn(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, "st_2")
	if err != nil || !word.Stop {
		t.Fatalf("KeepSharedTurn after cancel = %+v, %v, want Stop=true", word, err)
	}
	if err := f.database.FinishSharedTurn(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, "st_2", SharedFinish{
		State: "canceled", Reason: "stopped_by_teammate",
	}); err != nil {
		t.Fatalf("FinishSharedTurn canceled = %v", err)
	}

	// Now owner can claim st_1 (st_3 was already canceled) and finish it cleanly.
	claimed, err = f.database.NextShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice)
	if err != nil || claimed == nil || claimed.ID != "st_1" {
		t.Fatalf("owner NextShared after st_2 finished = %+v, %v", claimed, err)
	}
	if err := f.database.FinishSharedTurn(f.ctx, f.owner.ID, f.space.ID, ws.ID, memoryDevice, "st_1", SharedFinish{
		State: "done", Commit: "deadbeef", Document: json.RawMessage(`{"done":true}`),
	}); err != nil {
		t.Fatalf("FinishSharedTurn done = %v", err)
	}
	turns, _, err := f.database.SharedTurns(f.ctx, f.crew.ID, f.space.ID, ws.ID, chat.ID, "", nil, 20)
	if err != nil || len(turns) != 3 {
		t.Fatalf("SharedTurns = %+v, %v", turns, err)
	}
	states := map[string]string{}
	for _, turn := range turns {
		states[turn.ID] = turn.State
	}
	if states["st_1"] != "done" || states["st_2"] != "canceled" || states["st_3"] != "canceled" {
		t.Fatalf("final turn states = %+v", states)
	}
}

func TestSharedWorkspaceOfflineSkipStopReasonsAndResume(t *testing.T) {
	f := newRolesFixture(t, "sw-tend")
	f.confirmDevice(t, f.owner, memoryDevice)
	f.confirmDevice(t, f.crew, otherDevice)
	// Only crew's host is online; owner's host is offline.
	f.setHostOnline(t, "conn_crew_host", f.crew, otherDevice)

	ws, err := f.database.CreateSharedWorkspace(f.ctx, f.owner.ID, f.space.ID, NewSharedWorkspace{
		ID: "sw_t_1", Name: "Tend Repo", RepoURL: "https://github.com/acme/tend.git",
		BaseBranch: "main", Branch: "misty/shared/tend-1", EngineID: "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		u *User
		d string
	}{{f.owner, memoryDevice}, {f.crew, otherDevice}} {
		if _, err := f.database.JoinShared(f.ctx, m.u.ID, f.space.ID, ws.ID, m.d, SharedProgress{
			DeviceID: m.d, ProjectReady: true, SetupVersion: 1, AgentReady: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	chat, err := f.database.StartSharedChat(f.ctx, f.crew.ID, f.space.ID, ws.ID, "sc_t_1", "Tend")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AskShared(f.ctx, f.owner.ID, f.space.ID, ws.ID, "st_off", chat.ID, "Offline owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AskShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, "st_on", chat.ID, "Online crew"); err != nil {
		t.Fatal(err)
	}

	// First tend marks away_since; backdating past SharedAway skips offline owner and advances to crew.
	if err := f.database.TendSharedWorkspaces(f.ctx); err != nil {
		t.Fatalf("first TendSharedWorkspaces = %v", err)
	}
	if _, err := f.database.Conn.Exec(`UPDATE space_shared_turns SET away_since=now()-interval '30 seconds' WHERE id='st_off'`); err != nil {
		t.Fatal(err)
	}
	if err := f.database.TendSharedWorkspaces(f.ctx); err != nil {
		t.Fatalf("second TendSharedWorkspaces = %v", err)
	}
	claimed, err := f.database.NextShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice)
	if err != nil || claimed == nil || claimed.ID != "st_on" {
		t.Fatalf("crew NextShared after offline skip = %+v, %v", claimed, err)
	}
	var skippedState, skippedReason string
	if err := f.database.Conn.QueryRow(`SELECT state,reason FROM space_shared_turns WHERE id='st_off'`).Scan(&skippedState, &skippedReason); err != nil {
		t.Fatal(err)
	}
	if skippedState != "skipped" || skippedReason != "offline" {
		t.Fatalf("offline turn = (%q, %q), want (skipped, offline)", skippedState, skippedReason)
	}

	// Stopping on pull_failed, push_failed, secret_found halts queue until a ready member resumes to active.
	active := "active"
	for idx, reason := range []string{"pull_failed", "push_failed", "secret_found"} {
		turnID := claimed.ID
		nextID := "st_after_" + reason
		if _, err := f.database.AskShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, nextID, chat.ID, "After "+reason); err != nil {
			t.Fatal(err)
		}
		if err := f.database.FinishSharedTurn(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice, turnID, SharedFinish{
			State: "failed", Reason: reason,
		}); err != nil {
			t.Fatalf("FinishSharedTurn(%s) = %v", reason, err)
		}
		cur, err := f.database.SharedWorkspace(f.ctx, f.crew.ID, f.space.ID, ws.ID)
		if err != nil || cur.State != "stopped" || cur.StopReason != reason || cur.StoppedByTurn != turnID {
			t.Fatalf("workspace after %s = %+v, %v", reason, cur, err)
		}
		if blocked, err := f.database.NextShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice); err != nil || blocked != nil {
			t.Fatalf("NextShared while stopped (%s) = %+v, %v", reason, blocked, err)
		}
		resumed, err := f.database.ChangeSharedWorkspace(f.ctx, f.crew.ID, f.space.ID, ws.ID, SharedWorkspaceChange{State: &active})
		if err != nil || resumed.State != "active" || resumed.StopReason != "" {
			t.Fatalf("resume after %s = %+v, %v", reason, resumed, err)
		}
		claimed, err = f.database.NextShared(f.ctx, f.crew.ID, f.space.ID, ws.ID, otherDevice)
		if err != nil || claimed == nil || claimed.ID != nextID {
			t.Fatalf("NextShared after resume #%d (%s) = %+v, %v", idx, reason, claimed, err)
		}
	}
}
