package db

import (
	"encoding/json"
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

func TestScheduleHistory(t *testing.T) {
	f := newAgentThreadFixture(t)
	db, ctx, space, channel, user := f.database, f.ctx, f.space.ID, f.channel.ID, f.bob.ID
	host := testDevice(2)
	if _, err := db.HelloAccountDevice(ctx, user, "", host); err != nil {
		t.Fatal(err)
	}
	consent := func(allowed bool) {
		t.Helper()
		if _, err := db.SetDeviceRemoteControl(ctx, user, host.ID, allowed); err != nil {
			t.Fatal(err)
		}
	}
	consent(true)
	in := SpaceScheduleInput{ConversationID: channel, Target: host.ID, Name: "Review", Prompt: "Private draft", Schedule: "@daily", Enabled: true}
	task, err := db.UpsertSpaceSchedule(ctx, user, space, in)
	if err != nil {
		t.Fatal(err)
	}
	list := func() []ScheduleAttempt {
		t.Helper()
		items, err := db.SpaceScheduleHistory(ctx, user, space, task.ID, task.ConfigVersion)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	if len(list()) != 0 {
		t.Fatal("history before dispatch")
	}
	if _, err := db.SpaceScheduleHistory(ctx, f.alice.ID, space, task.ID, ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("other user: %v", err)
	}
	if _, err := db.SpaceScheduleHistory(ctx, user, space, task.ID, "stale"); !errors.Is(err, ErrScheduleChanged) {
		t.Fatalf("stale: %v", err)
	}
	thread, err := db.RunSpaceScheduleNowIfCurrent(ctx, user, space, task.ID, task.ConfigVersion)
	if err != nil {
		t.Fatal(err)
	}
	attempts := list()
	if len(attempts) != 1 || attempts[0].Status != "queued" || attempts[0].Automatic || attempts[0].ThreadID != thread || attempts[0].ChannelID != channel {
		t.Fatalf("manual: %+v", attempts)
	}
	queue, err := db.AgentThreadQueue(ctx, user, space, channel, thread)
	if err != nil || len(queue) != 1 || queue[0].ClientNonce != attempts[0].ID {
		t.Fatalf("queue identity: %v", err)
	}
	if err := db.WithdrawAgentQueueEntry(ctx, user, space, channel, thread, queue[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	if list()[0].Status != "removed" {
		t.Fatal("removed request still queued")
	}
	if _, err := db.Conn.ExecContext(ctx, `UPDATE space_schedules SET next_run_at=now() WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ProcessDueSchedules(ctx, 2); err != nil || n != 1 {
		t.Fatalf("automatic %d: %v", n, err)
	}
	attempts = list()
	if len(attempts) != 2 || !attempts[0].Automatic || attempts[0].Status != "queued" || attempts[1].ThreadID != thread {
		t.Fatalf("automatic history: %+v", attempts)
	}
	// Exercise the selected desktop's queue and lease transitions with a fixture
	// connection. No host process or model is involved.
	const conn = "i.schedule"
	if _, err := db.EnterDevicePresence(ctx, user, host.ID, conn, PresenceHost); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetDeviceReadiness(ctx, conn, user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	claim := func(threadID string) string {
		t.Helper()
		items, err := db.AgentThreadQueue(ctx, user, space, channel, threadID)
		if err != nil || len(items) != 1 {
			t.Fatalf("waiting for host: %v (%d)", err, len(items))
		}
		sent, err := db.ClaimAgentQueueEntry(ctx, user, space, channel, threadID, items[0].ID, AgentClaim{ConnectionID: conn}, fakeAgentConnections{conn: user})
		if err != nil || !sent.Lease || sent.Message == nil {
			t.Fatalf("agent claim: %v", err)
		}
		if row := list()[0]; row.Status != "running" || row.ThreadID != threadID {
			t.Fatalf("claimed run: %+v", row)
		}
		return sent.Message.ID
	}
	auto := attempts[0].ThreadID
	message := claim(auto)
	if _, _, err := db.PostAgentTurn(ctx, user, space, channel, auto, AgentTurn{
		ReplyTo: message, ConnectionID: conn, TurnNonce: "reply", Done: true,
		Body: json.RawMessage(`{"v":2,"done":true,"message":{"state":"completed","content":"reviewed"}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if row := list()[0]; row.Status != "replied" || row.ID != attempts[0].ID {
		t.Fatalf("reply for original dispatch: %+v", row)
	}
	if _, err := db.DeleteAgentThread(ctx, user, space, channel, auto); err != nil {
		t.Fatal(err)
	}
	if row := list()[0]; row.Status != "unavailable" || row.ThreadID != "" {
		t.Fatalf("deleted thread: %+v", row)
	}
	manual, err := db.RunSpaceScheduleNow(ctx, user, space, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim(manual)
	if _, err := db.StopAgentTurn(ctx, user, manual); err != nil {
		t.Fatal(err)
	}
	if row := list()[0]; row.Status != "stopped" {
		t.Fatalf("stopped request: %+v", row)
	}
	consent(false)
	if _, err := db.RunSpaceScheduleNow(ctx, user, space, task.ID); err == nil {
		t.Fatal("queue accepted disabled host")
	}
	attempts = list()
	if len(attempts) != 4 || attempts[0].Status != "failed" || attempts[0].ThreadID != "" {
		t.Fatalf("failed attempt: %+v", attempts)
	}
	if err := db.DeleteSpaceSchedule(ctx, user, space, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SpaceScheduleHistory(ctx, user, space, task.ID, ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleted schedule: %v", err)
	}
	if _, err := db.AgentThreadQueue(ctx, user, space, channel, thread); err != nil {
		t.Fatalf("schedule deletion removed the thread: %v", err)
	}
}
