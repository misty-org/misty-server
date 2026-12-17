// Branch launch and continuation adapted from T3 Code WorkflowAgentThreads
// at 3230a8a3. Copyright (c) 2026 T3 Tools Inc. MIT, see NOTICE.
package db

import (
	"context"
	"database/sql"
	"fmt"
)

// A flat list is the original wire format. Parallel lists contain two or
// more nonempty, ordered branches within the same 12-step budget.
func validWorkflowBranches(steps []WorkflowStep) bool {
	if len(steps) == 0 {
		return false
	}
	last := 0
	for i, step := range steps {
		// Once submitted, followers are independent queue entries. Until
		// execution outcomes can gate them, time only the final turn per FIFO.
		if step.TimeoutMS != 0 && (!step.TimeoutMS.valid() || (i+1 < len(steps) && steps[i+1].Branch == step.Branch)) {
			return false
		}
		if steps[0].Branch == 0 {
			if step.Branch != 0 {
				return false
			}
			continue
		}
		if step.Branch <= 0 || (step.Branch != last && step.Branch != last+1) {
			return false
		}
		last = step.Branch
	}
	return last == 0 || last >= 2
}

// A parallel run has no single fallback destination. Older workers see a
// NULL thread_id and cannot accidentally flatten a resumed run into thread 1.
// Both the branch and its server-issued thread live in the existing steps_json.
func (db *Database) createWorkflowThreadsTx(ctx context.Context, tx *sql.Tx, run *SpaceWorkflowRun) error {
	if run.Steps[0].Branch != 0 || timedWorkflow(run.Steps) {
		if err := privateWorkflowChannelTx(ctx, tx, run); err != nil {
			return err
		}
	}
	if _, err := cleanAgentTitle(&run.WorkflowName); err != nil {
		return err
	}
	var thread AgentThread
	for i := range run.Steps {
		step := &run.Steps[i]
		if i == 0 || step.Branch != run.Steps[i-1].Branch {
			title := run.WorkflowName
			if step.Branch > 0 {
				prefix := fmt.Sprintf("Branch %d / ", step.Branch)
				name := []rune(title)
				title = prefix + string(name[:min(len(name), MaxAgentTitleRunes-len(prefix))])
			}
			if err := db.createAgentThreadTx(ctx, tx, run.CreatedBy, run.SpaceID, run.ConversationID, AgentThreadInput{Title: &title}, &thread); err != nil {
				return err
			}
		}
		if step.Branch == 0 {
			run.ThreadID = thread.ID
			return nil
		}
		step.ThreadID = thread.ID
	}
	return nil
}

func privateWorkflowChannelTx(ctx context.Context, tx *sql.Tx, run *SpaceWorkflowRun) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversations
		WHERE id=$1 AND space_id=$2 AND kind='agent' AND audience='single' AND created_by_user_id=$3)`,
		run.ConversationID, run.SpaceID, run.CreatedBy).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrSpaceForbidden
	}
	return nil
}

func workflowAccessTx(ctx context.Context, tx *sql.Tx, run SpaceWorkflowRun, lock bool) error {
	if !validWorkflowBranches(run.Steps) {
		return ErrSpaceInvalid
	}
	if run.Steps[0].Branch == 0 {
		channel, thread, err := agentThreadAccessTx(ctx, tx, run.CreatedBy, run.SpaceID, run.ConversationID, run.ThreadID, lock)
		if err == nil && timedWorkflow(run.Steps) {
			return privateTimedThreadTx(ctx, tx, channel, thread, run.CreatedBy)
		}
		return err
	}
	if run.ThreadID != "" {
		return ErrSpaceInvalid
	}
	if err := privateWorkflowChannelTx(ctx, tx, &run); err != nil {
		return err
	}
	seen := map[string]bool{}
	var gate *WorkflowStep
	for i, step := range run.Steps {
		if step.Status == "waiting_approval" && gate == nil {
			gate = &run.Steps[i]
		}
		if i > 0 && step.Branch == run.Steps[i-1].Branch {
			if step.ThreadID != run.Steps[i-1].ThreadID {
				return ErrSpaceInvalid
			}
			continue
		}
		if step.ThreadID == "" || seen[step.ThreadID] {
			return ErrSpaceInvalid
		}
		seen[step.ThreadID] = true
		_, thread, err := agentThreadAccessTx(ctx, tx, run.CreatedBy, run.SpaceID, run.ConversationID, step.ThreadID, lock)
		if err != nil {
			return err
		}
		if thread.makerID != run.CreatedBy || thread.main || thread.imported {
			return ErrSpaceForbidden
		}
	}
	if pending := run.PendingApproval; pending != nil {
		if gate == nil || !gate.NeedsReview || pending.StepID != gate.ID || pending.ThreadID != gate.ThreadID ||
			pending.Title != gate.Name || pending.Details != gate.Prompt {
			return ErrWorkflowApprovalState
		}
	}
	return nil
}
