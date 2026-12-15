package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAutomationDispatch(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user, other := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID, f.alice.ID
	host := testDevice(2)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	consent := func(on bool) {
		t.Helper()
		if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, on); err != nil {
			t.Fatal(err)
		}
	}
	consent(true)
	verifyQueue := func(threadID string, count int) {
		t.Helper()
		queue, err := db.AgentThreadQueue(ctx, user, space, channel, threadID)
		if err != nil || len(queue) != count {
			t.Fatalf("queue = %+v, %v", queue, err)
		}
		for _, item := range queue {
			if item.SenderUserID != user || !item.HostOnly || item.Target == nil || *item.Target != host.ID {
				t.Fatalf("wrong target: %+v", item)
			}
		}
	}
	schedule := SpaceScheduleInput{ConversationID: channel, Target: host.ID, Name: "Daily review", Prompt: "Review updates", Schedule: "@daily", Enabled: true}
	unpinned := schedule
	unpinned.Target = ""
	if _, err := db.UpsertSpaceSchedule(ctx, user, space, unpinned); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("enabled schedule without a computer: %v", err)
	}
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, SpaceWorkflowRunInput{ConversationID: channel, WorkflowID: "release", Steps: []WorkflowStep{{ID: "first", Prompt: "review"}}}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("workflow without a computer: %v", err)
	}
	row, err := db.UpsertSpaceSchedule(ctx, user, space, schedule)
	if err != nil || row.Target != host.ID {
		t.Fatalf("saved %+v %v", row, err)
	}
	schedule.ID = row.ID
	schedule.Target = ""
	if _, err = db.UpsertSpaceSchedule(ctx, other, space, schedule); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("other updated %v", err)
	}
	if err = db.DeleteSpaceSchedule(ctx, other, space, row.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("other deleted %v", err)
	}
	if _, err = db.RunSpaceScheduleNow(ctx, other, space, row.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("other ran %v", err)
	}
	if rows, err := db.ListSpaceSchedules(ctx, other, space); err != nil || len(rows) != 0 {
		t.Fatalf("other read %+v %v", rows, err)
	}
	if rows, err := db.ListSpaceSchedules(ctx, user, space); err != nil || len(rows) != 1 || rows[0].Target != host.ID {
		t.Fatalf("owner read %+v %v", rows, err)
	}
	if updated, err := db.UpsertSpaceSchedule(ctx, user, space, schedule); err != nil || updated.Target != host.ID {
		t.Fatalf("update unpinned %+v %v", updated, err)
	}
	thread, err := db.RunSpaceScheduleNow(ctx, user, space, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	verifyQueue(thread, 1)
	if _, err = db.Conn.ExecContext(ctx, `UPDATE space_schedules SET next_run_at=now() WHERE id=$1`, row.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ProcessDueSchedules(ctx, 2); err != nil || n != 1 {
		t.Fatalf("worker ran %d, %v", n, err)
	}
	if rows, err := db.ListSpaceSchedules(ctx, user, space); err != nil || len(rows) != 1 || rows[0].LastStatus != "ok" {
		t.Fatalf("worker result %+v, %v", rows, err)
	}
	run, err := db.StartSpaceWorkflowRun(ctx, user, space, SpaceWorkflowRunInput{ConversationID: channel, WorkflowID: "release", Target: host.ID, Steps: []WorkflowStep{{ID: "a", Prompt: "review"}, {ID: "b", Prompt: "plan", NeedsReview: true}, {ID: "c", Prompt: "implement", NeedsReview: true}}})
	if err != nil || run.PendingApproval == nil || run.PendingApproval.StepID != "b" {
		t.Fatalf("run %+v %v", run, err)
	}
	verifyQueue(run.ThreadID, 1)
	if rows, err := db.ListSpaceWorkflowRuns(ctx, other, space); err != nil || len(rows) > 0 {
		t.Fatalf("other read %+v %v", rows, err)
	}
	if _, err = db.RespondSpaceWorkflowApproval(ctx, other, space, run.ID, true, "b"); !errors.Is(err, ErrWorkflowRunNotFound) {
		t.Fatalf("other approved: %v", err)
	}
	consent(false)
	if _, err = db.RespondSpaceWorkflowApproval(ctx, user, space, run.ID, true, "b"); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("disabled host: %v", err)
	}
	if rows, err := db.ListSpaceWorkflowRuns(ctx, user, space); err != nil || len(rows) != 1 || rows[0].PendingApproval == nil || rows[0].PendingApproval.StepID != "b" {
		t.Fatalf("pending state lost %+v %v", rows, err)
	}
	consent(true)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := db.RespondSpaceWorkflowApproval(ctx, user, space, run.ID, true, "b"); results <- err }()
	}
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, ErrWorkflowApprovalState) || b != nil {
		t.Fatalf("race %v %v", a, b)
	}
	verifyQueue(run.ThreadID, 2)
	if stopped, err := db.RespondSpaceWorkflowApproval(ctx, user, space, run.ID, false, "c"); err != nil || stopped.Status != "cancelled" {
		t.Fatalf("cancel %+v %v", stopped, err)
	}
	verifyQueue(run.ThreadID, 2)
}
