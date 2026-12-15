package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentScopeAppliesOnlyToNewThreadsAndNeverDowngrades(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "shadow")
	f := newAgentThreadFixture(t)
	d, ctx, space, actor, channel := f.database, f.ctx, f.space.ID, f.bob.ID, f.channel.ID
	old, err := d.ThreadEnvironment(ctx, actor, space, channel, f.main.ID, nil)
	if err != nil || old.State != "legacy" || old.Proposed == nil || !old.Proposed.HostRequired || !old.Proposed.CanRun || old.CanEdit {
		t.Fatalf("comparison %+v %v", old, err)
	}
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	old, err = d.ThreadEnvironment(ctx, actor, space, channel, f.main.ID, nil)
	if err != nil || old.State != "legacy" || old.Proposed != nil || !old.CanRun {
		t.Fatal("migrated legacy thread unexpectedly", old, err)
	}
	sibling, err := d.CreateAgentThread(ctx, actor, space, channel, AgentThreadInput{})
	if err != nil || sibling.EnvironmentRevision != 1 || !sibling.EnvironmentEnabled {
		t.Fatalf("new thread %+v %v", sibling, err)
	}
	check := func(channel, thread string) {
		t.Helper()
		env, err := d.ThreadEnvironment(ctx, actor, space, channel, thread, nil)
		if err != nil || env.State != "enforced" || !env.CanRun || env.Revision != 1 || len(env.Bindings) != 0 || len(env.Skills) != 0 {
			t.Fatalf("initial grant %+v %v", env, err)
		}
		if _, err = d.SendAgentThreadMessage(ctx, actor, space, channel, thread, AgentSend{Body: bodyFor("hi"), ClientNonce: "old", ConnectionID: "i.local"}, fakeAgentConnections{"i.local": actor}); !errors.Is(err, ErrAgentRequestStale) {
			t.Fatal("legacy client fallback", err)
		}
	}
	check(channel, sibling.ID)
	for _, audience := range []string{"single", "space"} {
		owner := actor
		if audience == "space" {
			owner = f.alice.ID
		}
		ch, _, err := d.CreateSpaceChannel(ctx, owner, space, NewSpaceChannel{Title: "fresh", Kind: "agent", Audience: audience, AgentID: bobAgentID})
		if err != nil {
			t.Fatal(err)
		}
		threads, err := d.AgentThreads(ctx, actor, space, ch.ID)
		if err != nil || len(threads) != 1 {
			t.Fatal(threads, err)
		}
		check(ch.ID, threads[0].ID)
	}
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "")
	another, err := d.CreateAgentThread(ctx, actor, space, channel, AgentThreadInput{})
	if err != nil {
		t.Fatal(err)
	}
	env, err := d.ThreadEnvironment(ctx, actor, space, channel, another.ID, nil)
	if err != nil || env.CanRun || env.Revision == 0 || env.State == "legacy" {
		t.Fatalf("rollout rollback broadened grant %+v %v", env, err)
	}
}

func TestAgentScopeConnectorRejectsAnotherVersionsThreadOrPrivateAgent(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	f := newAgentThreadFixture(t)
	d, ctx, space, channel, thread := f.database, f.ctx, f.space.ID, f.channel.ID, f.main.ID
	lib := artifactsFixture{rolesFixture: rolesFixture{database: d, ctx: ctx, space: f.space}}
	doc := lib.create(t, f.alice.ID, "brief.md", "Public")
	yes := true
	review := func(version int64) (AgentEnvironment, error) {
		return d.ThreadEnvironment(ctx, f.alice.ID, space, channel, thread, &AgentEnvironmentChange{Enabled: &yes, ArtifactID: doc.ID, Version: version, Revision: 1})
	}
	version := lib.versionInput(t, f.alice.ID, doc.ID, "foreign", 2)
	version.ThreadID = "another"
	if _, err := d.AddArtifactVersion(ctx, version); err != nil {
		t.Fatal(err)
	}
	if _, err := review(2); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatal("foreign version", err)
	}
	if _, err := addTestSpaceAgent(ctx, d, f.bob.ID, space, "agent-private", "Secret"); err != nil {
		t.Fatal(err)
	}
	f.grantAgentManager(t)
	version = lib.versionInput(t, f.bob.ID, doc.ID, "private", 3)
	version.AgentID = "agent-private"
	if _, err := d.AddArtifactVersion(ctx, version); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSpaceItemVisibility(ctx, f.bob.ID, space, "agent", "agent-private", VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	if _, err := review(3); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatal("private version", err)
	}
	version = lib.versionInput(t, f.alice.ID, doc.ID, "approved", 4)
	version.ThreadID = thread
	if _, err := d.AddArtifactVersion(ctx, version); err != nil {
		t.Fatal(err)
	}
	if env, err := review(4); err != nil || len(env.Bindings) != 1 {
		t.Fatal(env, err)
	}
}

func TestAgentScopeFolderRejectsChangedPermissionOrStop(t *testing.T) {
	f := newAgentThreadFixture(t)
	actor, d, ctx, space, channel, thread := f.bob.ID, f.database, f.ctx, f.space.ID, f.channel.ID, f.main.ID
	conns := fakeAgentConnections{"i.actor": actor}
	sent := f.send(t, f.bob, thread, "begin", "i.actor", conns)
	prepare := func() error {
		_, err := d.PrepareAgentChunk(ctx, actor, space, channel, thread, artifactDigest("x"), "i.actor", 1)
		return err
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.ControlAgentRun(ctx, actor, thread, sent.Message.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := prepare(); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("stopped writer", err)
	}
	if _, err := d.ReleaseAgentLease(ctx, thread, "i.actor"); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.bob, thread, "next", "i.actor", conns)
	f.grantAgentManager(t)
	if _, err := d.RecordAgentChunk(ctx, actor, space, channel, thread, artifactDigest("x"), "i.actor", NewAgentChunkObjectKey(), 1); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("stale grant wrote chunk", err)
	}
	if _, err := d.PutAgentFolder(ctx, actor, space, channel, thread, AgentFolderWrite{Version: 1, Body: bodyFor("manifest"), TurnNonce: "t", ConnectionID: "i.actor"}); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("stale grant wrote manifest", err)
	}
}

func TestAgentScopeDeadlineAndActionValidation(t *testing.T) {
	f := newAgentThreadFixture(t)
	actor, d, ctx, space, channel, thread := f.bob.ID, f.database, f.ctx, f.space.ID, f.channel.ID, f.main.ID
	sent := f.send(t, f.bob, thread, "m", "i.host", fakeAgentConnections{"i.host": actor})
	turn := AgentTurn{ConnectionID: "i.host", ReplyTo: sent.Message.ID, TurnNonce: "t", Body: json.RawMessage(`{"v":2,"invocationId":"run","items":[
 {"type":"approval_request","requestId":"untouched","status":"waiting","kind":"command","action":{"type":"command","command":"pwd"}},
 {"type":"approval_request","requestId":"unsafe","status":"waiting","kind":"command","action":{"type":"unavailable"}},
 {"type":"approval_request","requestId":"taken","status":"waiting","kind":"file-change","action":{"type":"file_change","changes":[{"path":"docs.md","kind":"write","after":"ok"}]}},
 {"type":"approval_request","requestId":"accepted","status":"waiting","kind":"command","action":{"type":"command","command":"pwd"}}
 ]}`)}
	if _, _, err := d.PostAgentTurn(ctx, actor, space, channel, thread, turn); err != nil {
		t.Fatal(err)
	}
	decide := func(id, answer string) (AgentDecision, error) {
		return d.DecideAgentRequest(ctx, actor, thread, "run", id, "", json.RawMessage(`{"decision":"`+answer+`"}`))
	}
	if _, err := decide("unsafe", "allow_once"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal("missing evidence", err)
	}
	if _, err := decide("accepted", "allow_thread"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal("broadened approval", err)
	}
	if _, err := decide("unsafe", "deny"); err != nil {
		t.Fatal("deny unavailable", err)
	}
	a, err := decide("accepted", "allow_once")
	if err != nil || a.ExpiresAtMS <= time.Now().UnixMilli() || a.ExpiresAtMS > time.Now().Add(61*time.Second).UnixMilli() {
		t.Fatalf("deadline %d %v", a.ExpiresAtMS, err)
	}
	b, err := decide("taken", "allow_once")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.AcknowledgeAgentAnswer(ctx, actor, "i.host", thread, a.MessageID, a.RequestID, a.ID); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("receipt before delivery", err)
	}
	if got, err := d.TakeAgentAnswer(ctx, b.ID); err != nil || got.ID != b.ID || got.ExpiresAtMS != b.ExpiresAtMS {
		t.Fatal("delivery", got, err)
	}
	exec(t, d, `UPDATE space_agent_requests SET expires_at=now()-interval '1 second',next_attempt=now() WHERE thread_id=$1`, thread)
	if _, err = decide("untouched", "allow_once"); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatal("late answer", err)
	}
	if got, err := d.TakeAgentAnswer(ctx, a.ID); err != nil || got.ID != "" {
		t.Fatal("late delivery", got, err)
	}
	page, err := d.SpaceAgentThreads(ctx, actor, space, "", 0)
	if err != nil || indexed(page, thread).CanApprove {
		t.Fatal("stale approval", err)
	}
	expired, err := d.ExpireAgentDecisions(ctx, "i")
	if err != nil || len(expired) != 4 {
		t.Fatal(expired, err)
	}
	for _, row := range expired {
		want := "expired"
		if row.ID == b.ID {
			want = "unknown_outcome"
		}
		if row.State != want || len(row.Decision) > 0 {
			t.Fatal("expired state", row)
		}
	}
	if ack, err := d.AcknowledgeAgentAnswer(ctx, actor, "i.host", thread, b.MessageID, b.RequestID, b.ID); err != nil || ack.State != "delivered" {
		t.Fatal("late receipt", ack, err)
	}
}

func TestAgentScopeAutomationCannotInheritReviewedGrants(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	f := newAgentThreadFixture(t)
	actor, d, ctx, space, channel := f.bob.ID, f.database, f.ctx, f.space.ID, f.channel.ID
	host := testDevice(2)
	if _, err := d.HelloAccountDevice(ctx, actor, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetDeviceRemoteControl(ctx, actor, host.ID, true); err != nil {
		t.Fatal(err)
	}
	schedule, err := d.UpsertSpaceSchedule(ctx, actor, space, SpaceScheduleInput{ConversationID: channel, Target: host.ID, Name: "Daily", Prompt: "check in", Schedule: "@daily", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := d.RunSpaceScheduleNow(ctx, actor, space, schedule.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string) {
		t.Helper()
		if count(t, d, `SELECT count(*) FROM space_agent_queue q JOIN space_agent_environments e ON e.thread_id=q.thread_id
           WHERE q.thread_id=$1 AND e.automatic AND e.enabled AND e.revision=1 AND e.artifact_id IS NULL AND q.host_only AND q.environment_scope<>''`, id) != 1 {
			t.Fatal("missing bounded automation grant")
		}
	}
	check(thread)
	run, err := d.StartSpaceWorkflowRun(ctx, actor, space, SpaceWorkflowRunInput{ConversationID: channel, WorkflowID: "workflow", Target: host.ID, Steps: []WorkflowStep{{ID: "first", Prompt: "first"}, {ID: "second", Prompt: "second", NeedsReview: true}}})
	if err != nil {
		t.Fatal(err)
	}
	check(run.ThreadID)
	enable := true
	if _, err = d.ThreadEnvironment(ctx, f.alice.ID, space, channel, run.ThreadID, &AgentEnvironmentChange{Revision: 1, Enabled: &enable}); err != nil {
		t.Fatal(err)
	}
	if _, err = d.RespondSpaceWorkflowApproval(ctx, actor, space, run.ID, true, "second"); !errors.Is(err, ErrAgentRequestStale) {
		t.Fatalf("approved changed grant %v", err)
	}
}
