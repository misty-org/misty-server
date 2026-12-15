package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A workflow dispatches prompts in order into a single thread. "queued" means
// the server has accepted the prompts. Completion belongs to the actual turns.
func (db *Database) dispatchWorkflowTx(ctx context.Context, tx *sql.Tx, run *SpaceWorkflowRun, approvedStep string) error {
	if run.Target == "" {
		return ErrSpaceInvalid
	}
	run.PendingApproval = nil
	for i := range run.Steps {
		step := &run.Steps[i]
		if step.Status != "pending" && step.Status != "waiting_approval" {
			continue
		}
		if step.NeedsReview && step.ID != approvedStep {
			run.Status = "waiting_approval"
			step.Status = "waiting_approval"
			run.PendingApproval = &WorkflowApproval{StepID: step.ID, Title: step.Name, Details: step.Prompt}
			return nil
		}
		if err := db.enqueueAutomationTx(ctx, tx, run.CreatedBy, run.SpaceID, run.ConversationID, run.ThreadID, step.Prompt, run.Target); err != nil {
			return err
		}
		now := time.Now().UTC()
		step.Status = "queued"
		step.StartedAt = &now
	}
	run.Status = "queued"
	return nil
}

func workflowPayload(run SpaceWorkflowRun) ([]byte, any) {
	steps, _ := json.Marshal(run.Steps)
	if run.PendingApproval == nil {
		return steps, nil
	}
	approval, _ := json.Marshal(run.PendingApproval)
	return steps, approval
}

func (db *Database) StartSpaceWorkflowRun(ctx context.Context, userID, spaceID string, in SpaceWorkflowRunInput) (SpaceWorkflowRun, error) {
	name := strings.TrimSpace(in.WorkflowName)
	if name == "" {
		name = in.WorkflowID
	}
	if strings.TrimSpace(in.ConversationID) == "" || strings.TrimSpace(in.WorkflowID) == "" || len(in.WorkflowID) > 128 || len(in.Steps) == 0 || len(in.Steps) > 12 {
		return SpaceWorkflowRun{}, ErrSpaceInvalid
	}
	run := SpaceWorkflowRun{ID: "wfrun_" + uuid.NewString(), SpaceID: spaceID, ConversationID: in.ConversationID, WorkflowID: in.WorkflowID, WorkflowName: name, CreatedBy: userID, StartedAt: time.Now().UTC(), Target: strings.TrimSpace(in.Target)}
	ids := map[string]bool{}
	for i, s := range in.Steps {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			id = fmt.Sprintf("step_%d", i+1)
		}
		if ids[id] || len(id) > 128 || len(s.Name) > 256 || strings.TrimSpace(s.Prompt) == "" || len(s.Prompt) > 32000 {
			return SpaceWorkflowRun{}, ErrSpaceInvalid
		}
		ids[id] = true
		run.Steps = append(run.Steps, WorkflowStep{ID: id, Name: s.Name, Prompt: s.Prompt, NeedsReview: s.NeedsReview, Status: "pending"})
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentQueueTargetTx(ctx, tx, userID, "", run.Target, false); err != nil {
			return err
		}
		var thread AgentThread
		if err := db.createAgentThreadTx(ctx, tx, userID, spaceID, in.ConversationID, AgentThreadInput{Title: &name}, &thread); err != nil {
			return err
		}
		run.ThreadID = thread.ID
		if err := db.dispatchWorkflowTx(ctx, tx, &run, ""); err != nil {
			return err
		}
		steps, approval := workflowPayload(run)
		_, err := tx.ExecContext(ctx, `INSERT INTO space_workflow_runs(id,space_id,conversation_id,workflow_id,workflow_name,status,thread_id,steps_json,pending_approval_json,created_by,started_at,target_device_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			run.ID, spaceID, in.ConversationID, in.WorkflowID, name, run.Status, run.ThreadID, steps, approval, userID, run.StartedAt, run.Target)
		return err
	})
	if err != nil {
		return SpaceWorkflowRun{}, err
	}
	return run, nil
}

func (db *Database) RespondSpaceWorkflowApproval(ctx context.Context, userID, spaceID, runID string, approved bool, stepIDs ...string) (SpaceWorkflowRun, error) {
	var run SpaceWorkflowRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var stepsRaw, approvalRaw []byte
		err := tx.QueryRowContext(ctx, `SELECT id,space_id,conversation_id,workflow_id,workflow_name,status,
 COALESCE(thread_id,''),steps_json,pending_approval_json,created_by,started_at,target_device_id
 FROM space_workflow_runs WHERE id=$1 AND space_id=$2 AND created_by=$3 FOR UPDATE`, runID, spaceID, userID).Scan(&run.ID, &run.SpaceID, &run.ConversationID, &run.WorkflowID, &run.WorkflowName, &run.Status, &run.ThreadID, &stepsRaw, &approvalRaw, &run.CreatedBy, &run.StartedAt, &run.Target)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkflowRunNotFound
		}
		if err != nil {
			return err
		}
		if _, _, err = agentThreadAccessTx(ctx, tx, userID, spaceID, run.ConversationID, run.ThreadID, true); err != nil {
			return err
		}
		var pending WorkflowApproval
		if run.Status != "waiting_approval" || json.Unmarshal(stepsRaw, &run.Steps) != nil || json.Unmarshal(approvalRaw, &pending) != nil || pending.StepID == "" {
			return ErrWorkflowApprovalState
		}
		stepID := ""
		if len(stepIDs) > 0 {
			stepID = stepIDs[0]
		}
		if stepID != pending.StepID && (len(run.Steps) != 1 || stepID != "") {
			return ErrWorkflowApprovalState
		}
		if approved {
			if err := db.dispatchWorkflowTx(ctx, tx, &run, pending.StepID); err != nil {
				return err
			}
		} else {
			now := time.Now().UTC()
			run.Status = "cancelled"
			run.FinishedAt = &now
			for i, s := range run.Steps {
				if s.Status == "pending" || s.Status == "waiting_approval" {
					run.Steps[i].Status = "cancelled"
					run.Steps[i].FinishedAt = &now
				}
			}
		}
		steps, approval := workflowPayload(run)
		_, err = tx.ExecContext(ctx, `UPDATE space_workflow_runs SET status=$2,steps_json=$3,pending_approval_json=$4,finished_at=$5 WHERE id=$1`, run.ID, run.Status, steps, approval, run.FinishedAt)
		return err
	})
	if err != nil {
		return SpaceWorkflowRun{}, err
	}
	return run, nil
}
