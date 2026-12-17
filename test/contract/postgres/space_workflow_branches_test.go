package db

import (
	"encoding/json"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestWorkflowParallelBranches(t *testing.T) {
	t.Setenv("MISTY_AGENT_ENVIRONMENTS", "1")
	f := newAgentThreadFixture(t)
	db, ctx, space, user := f.database, f.ctx, f.space.ID, f.bob.ID
	channel, _, err := db.CreateSpaceChannel(ctx, user, space, NewSpaceChannel{
		Title: "Private review", Kind: "agent", Audience: "single", AgentID: bobAgentID})
	if err != nil {
		t.Fatal(err)
	}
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
	request := SpaceWorkflowRunInput{ConversationID: channel.ID, Target: host.ID, WorkflowID: "parallel", IdempotencyKey: "one", Steps: []WorkflowStep{
		{Branch: 1, ID: "a", Prompt: "A", NeedsReview: true},
		{Branch: 1, ID: "a2", Prompt: "A2"},
		{Branch: 2, ID: "b", Prompt: "B"},
		{Branch: 2, ID: "b2", Prompt: "B2", NeedsReview: true},
		{Branch: 3, ID: "c", Prompt: "C", OutputJoin: []string{"(", ", ", " and ", ")"}},
	}}
	invalid := request
	invalid.ConversationID = f.channel.ID
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, invalid); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("shared channel: %v", err)
	}
	for _, steps := range [][]WorkflowStep{
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1}, {Branch: 1}}}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1}, {Branch: 2, Name: "b"}}}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1, Name: "__proto__"}, {Branch: 2, Name: "b"}}}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1, Name: "a"}, {Branch: 2, Name: "a"}}}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1}, {Branch: 2}}, OutputJoin: []string{"", "", ""}}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputFields: []WorkflowOutputField{{Branch: 1}, {Branch: 2}}}, {Prompt: "C", Branch: 3}},
		{{Prompt: "A"}, {Prompt: "B", Branch: 2}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 1}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 3}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2}, {Prompt: "C", Branch: 1}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, ThreadID: f.main.ID}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, QueueNonce: "forged"}},
		{{Prompt: "A", Branch: 1}, {Prompt: "B", Branch: 2, OutputJoin: []string{"", ""}}},
		{{Prompt: "A", Branch: 1, OutputJoin: []string{"", ""}}, {Prompt: "B", Branch: 2}},
	} {
		invalid = request
		invalid.Steps = steps
		if _, err := db.StartSpaceWorkflowRun(ctx, user, space, invalid); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("invalid routing: %v", err)
		}
	}
	run, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || run.ThreadID != "" || run.PendingApproval == nil || run.PendingApproval.StepID != "a" {
		t.Fatalf("run: %+v %v", run, err)
	}
	a, b, c := run.Steps[0].ThreadID, run.Steps[2].ThreadID, run.Steps[4].ThreadID
	if run.Steps[0].QueueNonce != "" || run.Steps[1].QueueNonce != "" || run.Steps[3].QueueNonce != "" ||
		run.Steps[2].QueueNonce == "" || run.Steps[4].QueueNonce == "" || run.Steps[2].QueueNonce == run.Steps[4].QueueNonce {
		t.Fatalf("unapproved or ambiguous queue links: %+v", run.Steps)
	}
	if a == b || b == c || c == a || a == "" || b == "" || c == "" || run.Steps[1].ThreadID != a || run.Steps[3].ThreadID != b || run.PendingApproval.ThreadID != a {
		t.Fatalf("invalid branch destinations: %+v", run.Steps)
	}
	queue := func(id string, prompts ...string) {
		t.Helper()
		rows, err := db.AgentThreadQueue(ctx, user, space, channel.ID, id)
		if err != nil || len(rows) != len(prompts) {
			t.Fatalf("queue %s: %+v %v", id, rows, err)
		}
		for i, item := range rows {
			var body struct{ Text string }
			if json.Unmarshal(item.Body, &body) != nil || body.Text != prompts[i] || item.ThreadID != id || item.SenderUserID != user ||
				!item.HostOnly || item.Target == nil || *item.Target != host.ID {
				t.Fatalf("foreign or reordered item: %+v", item)
			}
		}
	}
	queue(a)
	queue(b, "B")
	queue(c, "C")
	if rows, err := db.ListSpaceWorkflowRuns(ctx, f.alice.ID, space); err != nil || len(rows) != 0 {
		t.Fatalf("other user's history: %v %v", rows, err)
	}
	if _, err = db.RespondSpaceWorkflowStep(ctx, f.alice.ID, space, run.ID, true, "a", a); !errors.Is(err, ErrWorkflowRunNotFound) {
		t.Fatalf("other user's approval: %v", err)
	}
	for _, pair := range [][2]string{{"a", ""}, {"a", b}, {"b2", b}, {"a", f.main.ID}} {
		if _, err = db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, pair[0], pair[1]); !errors.Is(err, ErrWorkflowApprovalState) {
			t.Fatalf("wrong approval: %v", err)
		}
	}
	consent(false)
	if _, err = db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "a", a); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("revoked computer: %v", err)
	}
	consent(true)
	queue(a)
	approved, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "a", a)
	if err != nil || approved.PendingApproval == nil || approved.PendingApproval.StepID != "b2" || approved.PendingApproval.ThreadID != b {
		t.Fatalf("approval: %+v %v", approved, err)
	}
	if _, err = db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, true, "a", a); !errors.Is(err, ErrWorkflowApprovalState) {
		t.Fatalf("repeated approval: %v", err)
	}
	replay, err := db.StartSpaceWorkflowRun(ctx, user, space, request)
	if err != nil || replay.ID != run.ID || replay.PendingApproval == nil || replay.PendingApproval.ThreadID != b {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	queued, err := db.AgentThreadQueue(ctx, user, space, channel.ID, a)
	if err != nil || len(queued) != 2 || queued[0].ClientNonce != replay.Steps[0].QueueNonce ||
		queued[1].ClientNonce != replay.Steps[1].QueueNonce || replay.Steps[2].QueueNonce != run.Steps[2].QueueNonce ||
		replay.Steps[4].OutputJoin[2] != " and " {
		t.Fatalf("queue links or join changed: %+v %v", replay, err)
	}
	request.Steps[4].OutputJoin[1] = " + "
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, request); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("changed output replay: %v", err)
	}
	request.Steps[4].OutputJoin[1] = ", "
	request.Steps[1].Branch = 2
	if _, err := db.StartSpaceWorkflowRun(ctx, user, space, request); !errors.Is(err, ErrSpaceConflict) {
		t.Fatalf("rerouted replay: %v", err)
	}
	stopped, err := db.RespondSpaceWorkflowStep(ctx, user, space, run.ID, false, "b2", b)
	if err != nil || stopped.Status != "cancelled" || stopped.Steps[3].Status != "cancelled" || stopped.Steps[4].Status != "queued" {
		t.Fatalf("decline: %+v %v", stopped, err)
	}
	queue(a, "A", "A2")
	queue(b, "B")
	queue(c, "C")
	if rows, err := db.AgentThreads(ctx, user, space, channel.ID); err != nil || len(rows) != 4 {
		t.Fatalf("main and three new threads: %d %v", len(rows), err)
	}

	for _, named := range []bool{true, false} {
		typed := request
		typed.IdempotencyKey = "list"
		fields := []WorkflowOutputField{{Branch: 2}, {Branch: 1}}
		if named {
			typed.IdempotencyKey = "object"
			fields[0].Name = "summary"
			fields[1].Name = "status"
		}
		typed.Steps = []WorkflowStep{{Branch: 1, Prompt: "A", NeedsReview: true}, {Branch: 2, Prompt: "B", NeedsReview: true, OutputFields: fields}}
		before, err := db.StartSpaceWorkflowRun(ctx, user, space, typed)
		if err != nil {
			t.Fatal(err)
		}
		after, err := db.StartSpaceWorkflowRun(ctx, user, space, typed)
		if err != nil || before.ID != after.ID || len(after.Steps[1].OutputFields) != 2 || after.Steps[1].OutputFields[0] != fields[0] {
			t.Fatalf("result shape lost: %+v %v", after, err)
		}
		fields[0], fields[1] = fields[1], fields[0]
		if _, err := db.StartSpaceWorkflowRun(ctx, user, space, typed); !errors.Is(err, ErrSpaceConflict) {
			t.Fatalf("reordered projection: %v", err)
		}
	}
}
