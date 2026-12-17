// Agent timeout semantics adapted from T3 Code workflowAgent.ts at 3230a8a3.
// Copyright (c) 2026 T3 Tools Inc. MIT, see NOTICE.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
)

// The pinned host starts the clock at execution, after any queue wait and
// human approval. Zero in memory denotes omission only. Reject explicit null,
// zero, duplicate keys and non-integer JSON instead of losing a deadline.
type WorkflowTimeoutMS int

func (t WorkflowTimeoutMS) valid() bool { return t >= 1000 && t <= 86400000 }

func (t *WorkflowTimeoutMS) UnmarshalJSON(data []byte) error {
	var n int
	if *t != 0 || json.Unmarshal(data, &n) != nil || !WorkflowTimeoutMS(n).valid() {
		return ErrSpaceInvalid
	}
	*t = WorkflowTimeoutMS(n)
	return nil
}

func timedWorkflow(steps []WorkflowStep) bool {
	for _, step := range steps {
		if step.TimeoutMS != 0 {
			return true
		}
	}
	return false
}

// User message bodies are otherwise opaque JSON. Reserve only the top-level
// timeout field for the server-authored workflow envelope.
func workflowBodyTimeout(body json.RawMessage) (WorkflowTimeoutMS, bool) {
	var fields struct {
		Timeout json.RawMessage `json:"workflow_timeout_ms"`
	}
	if json.Unmarshal(body, &fields) != nil || fields.Timeout == nil {
		return 0, false
	}
	var duration WorkflowTimeoutMS
	if json.Unmarshal(fields.Timeout, &duration) != nil {
		return 0, true
	}
	return duration, true
}

func privateTimedThreadTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, thread *agentThreadRow, actor string) error {
	if thread.makerID != actor || thread.main || thread.imported || thread.importing {
		return ErrSpaceForbidden
	}
	run := SpaceWorkflowRun{SpaceID: channel.spaceID, ConversationID: channel.conversationID, CreatedBy: actor}
	if err := privateWorkflowChannelTx(ctx, tx, &run); err != nil {
		return err
	}
	readers, err := agentThreadReadersTx(ctx, tx, thread.id)
	if err != nil {
		return err
	}
	if len(readers) != 1 || readers[0] != actor {
		return ErrSpaceForbidden
	}
	return nil
}

func validTimedClaim(entry *AgentQueueEntry, in AgentClaim, user string) bool {
	return in.WorkflowTimeouts && in.EnvironmentSchema == 1 && in.DeviceID != "" && in.ConnectionID != "" &&
		len(in.Body) == 0 && entry.HostOnly && entry.Pinned && entry.scope != "" && entry.EditedAt == nil &&
		entry.Target != nil && *entry.Target == in.DeviceID && entry.TargetUserID != nil &&
		*entry.TargetUserID == user && entry.SenderUserID == user
}
