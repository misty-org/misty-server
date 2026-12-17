// Workflow deadline and restart boundaries adapted from T3 Workflows.test.ts
// at 3230a8a3. Copyright (c) 2026 T3 Tools Inc. MIT, see NOTICE.
package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestWorkflowTimeoutPinnedQueueAndLease(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	f := newAgentThreadFixture(t)
	db, ctx, space, user := f.database, f.ctx, f.space.ID, f.bob.ID
	room, _, err := db.CreateSpaceChannel(ctx, user, space, NewSpaceChannel{
		Title: "Timed review", Kind: "agent", Audience: "single", AgentID: bobAgentID})
	if err != nil {
		t.Fatal(err)
	}
	host, other := testDevice(2), testDevice(3)
	for _, device := range []AccountDevice{host, other} {
		if _, err := db.HelloAccountDevice(ctx, user, "", device); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SetDeviceRemoteControl(ctx, user, device.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range [][3]string{{host.ID, "i.host", PresenceHost}, {host.ID, "i.app", PresenceApp}, {other.ID, "i.other", PresenceHost}} {
		if _, err := db.EnterDevicePresence(ctx, user, p[0], p[1], p[2]); err != nil {
			t.Fatal(err)
		}
	}
	conns := fakeAgentConnections{"i.host": user, "i.app": user, "i.other": user}
	request := SpaceWorkflowRunInput{ConversationID: room.ID, WorkflowID: "bounded", Target: host.ID, IdempotencyKey: "timed-once",
		Steps: []WorkflowStep{{ID: "review", Prompt: "private task", NeedsReview: true, TimeoutMS: 60000}}}
	invalid := request
	invalid.ConversationID = f.channel.ID
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, invalid); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("shared workflow: %v", err)
	}
	invalid = request
	invalid.Target = ""
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, invalid); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("unbound workflow: %v", err)
	}
	run, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || run.PendingApproval == nil || run.ThreadID == "" || run.Steps[0].TimeoutMS != 60000 {
		t.Fatalf("gate: %v", err)
	}
	thread := run.ThreadID
	queue := func(n int) []AgentQueueEntry {
		t.Helper()
		rows, err := db.AgentThreadQueue(ctx, user, space, room.ID, thread)
		if err != nil || len(rows) != n {
			t.Fatalf("got %d queued, want %d: %v", len(rows), n, err)
		}
		return rows
	}
	queue(0)
	if _, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "wrong", ""); !errors.Is(err, ErrWorkflowApprovalState) {
		t.Fatalf("wrong gate: %v", err)
	}
	approved, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "review", "")
	if err != nil || approved.PendingApproval != nil || approved.Steps[0].TimeoutMS != 60000 {
		t.Fatalf("approval: %v", err)
	}
	replayed, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || replayed.ID != run.ID || replayed.Steps[0].TimeoutMS != 60000 {
		t.Fatalf("replay: %v", err)
	}
	for _, value := range []WorkflowTimeoutMS{0, 2000} {
		changed := request
		changed.Steps = append([]WorkflowStep(nil), request.Steps...)
		changed.Steps[0].TimeoutMS = value
		if _, err := db.StartSpaceWorkflowRun(ctx, user, space, changed); !errors.Is(err, ErrSpaceConflict) {
			t.Fatalf("changed timeout: %v", err)
		}
	}
	entry := queue(1)[0]
	var payload struct {
		Timeout int `json:"workflow_timeout_ms"`
	}
	if json.Unmarshal(entry.Body, &payload) != nil || payload.Timeout != 60000 || !entry.HostOnly || !entry.Pinned || entry.Target == nil || *entry.Target != host.ID {
		t.Fatal("timed step lost host or duration")
	}
	if _, err := db.AnnounceTargetedQueueHeads(ctx, user, host.ID, conns); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next'
		AND payload->>'entry_id'=$1 AND payload->'workflow_timeouts'='true'::jsonb
		AND NOT (payload ? 'workflow_timeout_ms') AND NOT (payload ? 'body')`, entry.ID) < 2 {
		t.Fatal("missing timeout capability on initial or reconnect wakeup")
	}
	if _, err := db.EditAgentQueueEntry(ctx, user, space, room.ID, thread, entry.ID, bodyFor("unlimited")); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("edit: %v", err)
	}
	if _, err := db.AgentQueueEditHold(ctx, user, space, room.ID, thread, entry.ID, "acquire", AgentQueueEdit{EditID: "ca02a62d-b61b-44a8-a221-37244f688f10", ExpectedRevision: entry.Revision}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("edit hold: %v", err)
	}
	for _, target := range []string{"", other.ID} {
		if _, err := db.RetargetAgentQueueEntry(ctx, user, space, room.ID, thread, entry.ID, host.ID, target, conns); !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("retarget: %v", err)
		}
	}
	forged := AgentSend{Body: entry.Body, ClientNonce: "forged", EnvironmentRevision: 1, HostOnly: true, Target: host.ID}
	if _, err := db.SendAgentThreadMessage(ctx, user, space, room.ID, thread, forged, conns); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("forged body: %v", err)
	}
	claim := func(in AgentClaim) (AgentSent, error) {
		return db.ClaimAgentQueueEntry(ctx, user, space, room.ID, thread, entry.ID, in, conns)
	}
	valid := AgentClaim{ConnectionID: "i.host", DeviceID: host.ID, EnvironmentSchema: 1, WorkflowTimeouts: true}
	for _, alter := range []func(*AgentClaim){
		func(c *AgentClaim) { c.WorkflowTimeouts = false }, func(c *AgentClaim) { c.EnvironmentSchema = 0 },
		func(c *AgentClaim) { c.DeviceID = other.ID }, func(c *AgentClaim) { c.ConnectionID = "i.app" },
		func(c *AgentClaim) { c.ConnectionID = "i.other" }, func(c *AgentClaim) { c.Body = bodyFor("override") },
		func(c *AgentClaim) { c.ExpectedRevision = "stale" },
	} {
		bad := valid
		alter(&bad)
		if out, err := claim(bad); err == nil || out.Lease {
			t.Fatal("unsafe claim succeeded")
		}
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, false); err != nil {
		t.Fatal(err)
	}
	if out, err := claim(valid); err == nil || out.Lease {
		t.Fatal("revoked host acquired lease")
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	if queue(1)[0].Revision != entry.Revision {
		t.Fatal("guard changed the queued step")
	}
	if out, err := claim(valid); !errors.Is(err, ErrAgentEngineNotReady) || out.Lease {
		t.Fatalf("unready engine: %v", err)
	}
	if _, _, err := db.SetDeviceReadiness(ctx, valid.ConnectionID, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	out, err := claim(valid)
	if err != nil || !out.Lease || out.Message == nil || string(out.Message.Body) != string(entry.Body) || out.Message.ClientNonce != entry.ClientNonce || out.EnvironmentSchema != 1 {
		t.Fatalf("capable host claim: %v", err)
	}
	queue(0)
}

func TestWorkflowTimeoutBranchOrdering(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	f := newAgentThreadFixture(t)
	db, ctx, space, user := f.database, f.ctx, f.space.ID, f.bob.ID
	room, _, err := db.CreateSpaceChannel(ctx, user, space, NewSpaceChannel{Title: "Private branches", Kind: "agent", Audience: "single", AgentID: bobAgentID})
	if err != nil {
		t.Fatal(err)
	}
	host := testDevice(4)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := db.StartSpaceWorkflowRun(ctx, user, space, SpaceWorkflowRunInput{ConversationID: room.ID, WorkflowID: "parallel", Target: host.ID, Steps: []WorkflowStep{
		{ID: "a", Branch: 1, Prompt: "first"}, {ID: "b", Branch: 1, Prompt: "last", TimeoutMS: 1000},
		{ID: "c", Branch: 2, Prompt: "parallel", TimeoutMS: 86400000, NeedsReview: true},
	}})
	if err != nil || run.PendingApproval == nil || run.PendingApproval.ThreadID == "" {
		t.Fatalf("parallel gate: %v", err)
	}
	thread := run.Steps[0].ThreadID
	q, err := db.AgentThreadQueue(ctx, user, space, room.ID, thread)
	if err != nil || len(q) != 2 {
		t.Fatalf("first branch queue: %v", err)
	}
	if count(t, db, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next' AND payload->>'entry_id'=$1 AND payload ? 'workflow_timeouts'`, q[0].ID) != 0 {
		t.Fatal("untimed wakeup changed")
	}
	for _, pair := range [][2]int{{0, 1}, {1, 0}} {
		a, b := q[pair[0]], q[pair[1]]
		err := db.ReorderAgentQueueEntry(ctx, user, space, room.ID, thread, a.ID, AgentQueueOrder{Position: a.Position, DestinationID: b.ID, DestinationPosition: b.Position})
		if !errors.Is(err, ErrSpaceForbidden) {
			t.Fatalf("reorder: %v", err)
		}
	}
	if _, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "c", thread); !errors.Is(err, ErrWorkflowApprovalState) {
		t.Fatalf("wrong thread: %v", err)
	}
	if _, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "c", run.PendingApproval.ThreadID); err != nil {
		t.Fatal(err)
	}
	if err := db.WithdrawAgentQueueEntry(ctx, user, space, room.ID, thread, q[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `SELECT count(*) FROM space_events WHERE event_type='agent_thread.queue_next' AND payload->>'entry_id'=$1 AND payload->'workflow_timeouts'='true'::jsonb`, q[1].ID) != 1 {
		t.Fatal("successor wakeup lost capability")
	}
}
