package db

import (
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"strings"
	"testing"
)

func TestWorkflowStartReplay(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	host := testDevice(2)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, true); err != nil {
		t.Fatal(err)
	}
	request := SpaceWorkflowRunInput{ConversationID: channel, Target: host.ID, WorkflowID: "review",
		IdempotencyKey: "attempt-1", Steps: []WorkflowStep{{Name: "Look", Prompt: "review"}, {Name: "Wait", Prompt: "propose edits", NeedsReview: true}}}
	type answer struct {
		run SpaceWorkflowRun
		err error
	}
	results := make(chan answer, 4)
	for i := 0; i < cap(results); i++ {
		go func() { r, err := db.StartSpaceWorkflowRun(ctx, user, space, request); results <- answer{r, err} }()
	}
	var original SpaceWorkflowRun
	for i := 0; i < cap(results); i++ {
		result := <-results
		if result.err != nil || result.run.ID == "" || result.run.PendingApproval == nil {
			t.Fatalf("start %d: %+v", i, result)
		}
		if i > 0 && (result.run.ID != original.ID || result.run.ThreadID != original.ThreadID) {
			t.Fatal("duplicate thread")
		}
		original = result.run
	}
	if rows, err := db.ListSpaceWorkflowRuns(ctx, user, space); err != nil || len(rows) != 1 {
		t.Fatalf("runs: %d %v", len(rows), err)
	}
	if q, err := db.AgentThreadQueue(ctx, user, space, channel, original.ThreadID); err != nil || len(q) != 1 {
		t.Fatalf("queue: %d %v", len(q), err)
	}
	conflict := request
	conflict.Steps = append([]WorkflowStep(nil), request.Steps...)
	conflict.Steps[1].NeedsReview = false
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, conflict); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("changed approval: %v", err)
	}
	conflict.Steps[1] = request.Steps[1]
	conflict.Steps[0].Prompt = "different"
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, conflict); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("different prompt: %v", err)
	}
	if _, err := db.RespondSpaceWorkflowApproval(ctx, user, space, original.ID, false, original.PendingApproval.StepID); err != nil {
		t.Fatal(err)
	}
	replay, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || replay.ID != original.ID || replay.FinishedAt == nil || replay.Status != "cancelled" || replay.PendingApproval != nil {
		t.Fatalf("replay after cancellation: %+v %v", replay, err)
	}
	request.IdempotencyKey = "attempt-2"
	second, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || second.ID == original.ID || second.ThreadID == original.ThreadID {
		t.Fatalf("new start: %+v %v", second, err)
	}
	request.IdempotencyKey = strings.Repeat("x", 201)
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, request); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("long key: %v", err)
	}
	if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, false); err != nil {
		t.Fatal(err)
	}
	request.IdempotencyKey = "attempt-1"
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, request); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("replay after device revocation: %v", err)
	}
}

func TestWorkflowHistoryPages(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	// All timestamps are identical so only id can break the tie.
	exec(t, db, `INSERT INTO space_workflow_runs(id,space_id,conversation_id,workflow_id,workflow_name,status,created_by,started_at)
    SELECT 'wfrun_'||lpad(n::text,3,'0'),$1,$2,'review','Review','queued',$3,now() FROM generate_series(1,53) n`, space, channel, user)
	first, err := db.SpaceWorkflowHistory(ctx, user, space, "")
	if err != nil || len(first.Runs) != 50 || first.Before != "wfrun_004" {
		t.Fatalf("first: %d %q %v", len(first.Runs), first.Before, err)
	}
	second, err := db.SpaceWorkflowHistory(ctx, user, space, first.Before)
	if err != nil || len(second.Runs) != 3 || second.Runs[0].ID != "wfrun_003" || second.Before != "" {
		t.Fatalf("second: %d %q %v", len(second.Runs), second.Before, err)
	}
	for _, check := range []struct{ owner, cursor string }{{f.alice.ID, first.Before}, {user, "unknown"}} {
		page, err := db.SpaceWorkflowHistory(ctx, check.owner, space, check.cursor)
		if err != nil || len(page.Runs) != 0 || page.Before != "" {
			t.Fatalf("unexpected history: %d %v", len(page.Runs), err)
		}
	}
}
