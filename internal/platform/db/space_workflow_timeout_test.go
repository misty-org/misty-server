package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkflowTimeoutStepWireFormat(t *testing.T) {
	var step WorkflowStep
	if err := json.Unmarshal([]byte(`{"id":"one","message":"review"}`), &step); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(step)
	if err != nil || strings.Contains(string(encoded), "timeout") {
		t.Fatalf("untimed step changed: %v", err)
	}
	for _, duration := range []WorkflowTimeoutMS{1000, 60000, 86400000} {
		step.TimeoutMS = duration
		encoded, err := json.Marshal(step)
		if err != nil {
			t.Fatal(err)
		}
		var stored WorkflowStep
		if err := json.Unmarshal(encoded, &stored); err != nil || stored.TimeoutMS != duration {
			t.Fatalf("timeout not preserved: %v", err)
		}
	}
}

func TestWorkflowTimeoutLastTurnPerBranch(t *testing.T) {
	step := func(branch int, ms WorkflowTimeoutMS) WorkflowStep {
		return WorkflowStep{Branch: branch, TimeoutMS: ms}
	}
	for _, valid := range [][]WorkflowStep{
		{step(0, 1000)},
		{step(0, 0), step(0, 86400000)},
		{step(1, 0), step(1, 2000), step(2, 4000)},
		{step(1, 5000), step(2, 0), step(2, 3000)},
	} {
		if !validWorkflowBranches(valid) {
			t.Fatal("rejected valid final deadline")
		}
	}
	for _, invalid := range [][]WorkflowStep{
		{step(0, -1)}, {step(0, 999)}, {step(0, 86400001)},
		{step(0, 1000), step(0, 0)},
		{step(1, 1000), step(1, 2000), step(2, 0)},
		{step(1, 0), step(2, 5000), step(2, 0)},
		{step(1, 1000), step(2, 1000), step(1, 0)},
		{step(0, 5000), step(1, 0)},
	} {
		if validWorkflowBranches(invalid) {
			t.Fatal("accepted out-of-range or non-final deadline")
		}
	}
}

func TestWorkflowTimeoutIdempotenceMatchesImmutableInput(t *testing.T) {
	stored := SpaceWorkflowRun{Steps: []WorkflowStep{{ID: "review", TimeoutMS: 3000, NeedsReview: true, Status: "queued", QueueNonce: "auto_123"}}}
	request := SpaceWorkflowRun{Steps: []WorkflowStep{{ID: "review", TimeoutMS: 3000, NeedsReview: true}}}
	if !sameWorkflowRequest(stored, request) {
		t.Fatal("progress prevented retry")
	}
	for _, duration := range []WorkflowTimeoutMS{0, 1000, 4000} {
		request.Steps[0].TimeoutMS = duration
		if sameWorkflowRequest(stored, request) {
			t.Fatal("changed timeout accepted")
		}
	}
}

func TestWorkflowTimeoutReservedEnvelope(t *testing.T) {
	for _, body := range []string{`{"v":1,"text":"workflow_timeout_ms"}`, `"legacy"`, `{"meta":{"workflow_timeout_ms":8000}}`} {
		if _, timed := workflowBodyTimeout([]byte(body)); timed {
			t.Fatal("reserved nested or opaque data")
		}
	}
	for _, body := range []string{`{"workflow_timeout_ms":null}`, `{"workflow_timeout_ms":-1}`, `{"workflow_timeout_ms":"1000"}`, `{"workflow_timeout_ms":86400001}`, `{"workflow_timeout_ms":1000.0}`} {
		if n, timed := workflowBodyTimeout([]byte(body)); !timed || n != 0 {
			t.Fatal("invalid timeout treated as ordinary input")
		}
	}
	if n, timed := workflowBodyTimeout([]byte(`{"workflow_timeout_ms":60000}`)); !timed || n != 60000 {
		t.Fatal("sealed duration lost")
	}
}

func TestWorkflowTimeoutClaimNeedsExactConnection(t *testing.T) {
	owner, device, other := "owner", "device", "other"
	valid := AgentQueueEntry{SenderUserID: owner, Target: &device, TargetUserID: &owner, HostOnly: true, Pinned: true, scope: "verified"}
	claim := AgentClaim{ConnectionID: "i.host", DeviceID: device, EnvironmentSchema: 1, WorkflowTimeouts: true}
	if !validTimedClaim(&valid, claim, owner) {
		t.Fatal("valid host rejected")
	}
	for _, change := range []func(*AgentQueueEntry, *AgentClaim){
		func(e *AgentQueueEntry, _ *AgentClaim) { e.Pinned = false },
		func(e *AgentQueueEntry, _ *AgentClaim) { e.HostOnly = false },
		func(e *AgentQueueEntry, _ *AgentClaim) { e.scope = "" },
		func(e *AgentQueueEntry, _ *AgentClaim) { e.Target = nil },
		func(e *AgentQueueEntry, _ *AgentClaim) { e.TargetUserID = nil },
		func(e *AgentQueueEntry, _ *AgentClaim) { e.TargetUserID = &other },
		func(_ *AgentQueueEntry, c *AgentClaim) { c.ConnectionID = "" },
		func(_ *AgentQueueEntry, c *AgentClaim) { c.DeviceID = other },
		func(_ *AgentQueueEntry, c *AgentClaim) { c.WorkflowTimeouts = false },
		func(_ *AgentQueueEntry, c *AgentClaim) { c.EnvironmentSchema = 2 },
		func(_ *AgentQueueEntry, c *AgentClaim) { c.Body = json.RawMessage(`{}`) },
	} {
		e, c := valid, claim
		change(&e, &c)
		if validTimedClaim(&e, c, owner) {
			t.Fatal("unbound claim accepted")
		}
	}
}
