package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Each branch is a FIFO. Stop at its first gate but keep submitting independent
// branches. Only the first unanswered gate may be decided on this revision.
// "queued" means accepted. Completion belongs to the actual local turns.
func (db *Database) dispatchWorkflowTx(ctx context.Context, tx *sql.Tx, run *SpaceWorkflowRun, approvedStep string) error {
	if run.Target == "" {
		return ErrSpaceInvalid
	}
	run.PendingApproval = nil
	blocked := make(map[int]bool)
	for i := range run.Steps {
		step := &run.Steps[i]
		if blocked[step.Branch] || (step.Status != "pending" && step.Status != "waiting_approval") {
			continue
		}
		if step.NeedsReview && step.ID != approvedStep {
			blocked[step.Branch] = true
			step.Status = "waiting_approval"
			if run.PendingApproval == nil {
				run.PendingApproval = &WorkflowApproval{StepID: step.ID, ThreadID: step.ThreadID, Title: step.Name, Details: step.Prompt}
			}
			continue
		}
		threadID := run.ThreadID
		if step.Branch != 0 {
			threadID = step.ThreadID
		}
		// The queue carries its nonce into the person message when claimed.
		// Never infer a workflow reply by prompt text or thread recency.
		nonce := "auto_" + uuid.NewString()
		if err := db.enqueueWorkflowPromptTx(ctx, tx, run.CreatedBy, run.SpaceID, run.ConversationID, threadID, step.Prompt, run.Target, nonce, step.TimeoutMS); err != nil {
			return err
		}
		step.QueueNonce = nonce
		now := time.Now().UTC()
		step.Status = "queued"
		step.StartedAt = &now
	}
	run.Status = "queued"
	if run.PendingApproval != nil {
		run.Status = "waiting_approval"
	}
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

const workflowRunSelect = `SELECT id,space_id,conversation_id,workflow_id,workflow_name,status,
 COALESCE(thread_id,''),steps_json,pending_approval_json,created_by,started_at,finished_at,target_device_id
 FROM space_workflow_runs`

func scanWorkflowRun(row interface{ Scan(...any) error }) (SpaceWorkflowRun, error) {
	var run SpaceWorkflowRun
	var steps, approval []byte
	if err := row.Scan(&run.ID, &run.SpaceID, &run.ConversationID, &run.WorkflowID, &run.WorkflowName,
		&run.Status, &run.ThreadID, &steps, &approval, &run.CreatedBy, &run.StartedAt, &run.FinishedAt, &run.Target); err != nil {
		return SpaceWorkflowRun{}, err
	}
	if err := json.Unmarshal(steps, &run.Steps); err != nil {
		return SpaceWorkflowRun{}, err
	}
	if run.Steps == nil {
		run.Steps = []WorkflowStep{}
	}
	if len(approval) > 0 {
		if err := json.Unmarshal(approval, &run.PendingApproval); err != nil {
			return SpaceWorkflowRun{}, err
		}
	}
	if run.FinishedAt != nil {
		end := run.FinishedAt.UTC()
		run.FinishedAt = &end
	}
	return run, nil
}

var workflowResultName = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]{0,63}$")

// T3's Schema.Array(Schema.String) and flat Schema.Struct over Effect.all.
// One use of each branch bounds expansion. No expression or reply is stored.
func validOutputFields(fields []WorkflowOutputField, count int) bool {
	if count < 2 || count > 12 || len(fields) != count {
		return false
	}
	named := fields[0].Name != ""
	names := make(map[string]bool)
	seen := make(map[int]bool)
	for _, field := range fields {
		if field.Branch < 1 || field.Branch > count || seen[field.Branch] || (field.Name != "") != named {
			return false
		}
		if named {
			if !workflowResultName.MatchString(field.Name) || field.Name == "__proto__" || field.Name == "prototype" || field.Name == "constructor" || names[field.Name] {
				return false
			}
			names[field.Name] = true
		}
		seen[field.Branch] = true
	}
	return true
}

// Compare only immutable inputs. An earlier attempt may have reached another
// review or been cancelled while the first response was in transit.
func sameWorkflowRequest(before, requested SpaceWorkflowRun) bool {
	if before.ConversationID != requested.ConversationID || before.Target != requested.Target ||
		before.WorkflowID != requested.WorkflowID || before.WorkflowName != requested.WorkflowName ||
		len(before.Steps) != len(requested.Steps) {
		return false
	}
	for i, a := range before.Steps {
		b := requested.Steps[i]
		if a.ID != b.ID || a.Name != b.Name || a.Prompt != b.Prompt || a.NeedsReview != b.NeedsReview || a.Branch != b.Branch ||
			a.TimeoutMS != b.TimeoutMS || !slices.Equal(a.OutputJoin, b.OutputJoin) || !slices.Equal(a.OutputFields, b.OutputFields) {
			return false
		}
	}
	return true
}

// Serialize the lookup and creation *before* creating a thread or enqueuing
// anything. The run's primary key is durable. Never store raw request keys.
func existingWorkflowTx(ctx context.Context, tx *sql.Tx, requested SpaceWorkflowRun) (SpaceWorkflowRun, bool, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "workflows:start:"+requested.ID); err != nil {
		return SpaceWorkflowRun{}, false, err
	}
	run, err := scanWorkflowRun(tx.QueryRowContext(ctx, workflowRunSelect+` WHERE id=$1 AND space_id=$2 AND created_by=$3`, requested.ID, requested.SpaceID, requested.CreatedBy))
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceWorkflowRun{}, false, nil
	}
	if err != nil {
		return SpaceWorkflowRun{}, false, err
	}
	if err := workflowAccessTx(ctx, tx, run, false); err != nil {
		return SpaceWorkflowRun{}, false, err
	}
	if !sameWorkflowRequest(run, requested) {
		return SpaceWorkflowRun{}, false, ErrSpaceConflict
	}
	return run, true, nil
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
	key := strings.TrimSpace(in.IdempotencyKey)
	if len(key) > 200 || (in.IdempotencyKey != "" && key == "") {
		return SpaceWorkflowRun{}, ErrSpaceInvalid
	}
	if key != "" {
		scope, _ := json.Marshal([4]string{"misty:workflow:start:v1", userID, spaceID, key})
		run.ID = "wfrun_" + uuid.NewHash(sha256.New(), uuid.NameSpaceOID, scope, 8).String()
	}
	ids := map[string]bool{}
	for i, s := range in.Steps {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			id = fmt.Sprintf("step_%d", i+1)
		}
		if s.ThreadID != "" || s.QueueNonce != "" || ids[id] || len(id) > 128 || len(s.Name) > 256 || strings.TrimSpace(s.Prompt) == "" || len(s.Prompt) > 32000 {
			return SpaceWorkflowRun{}, ErrSpaceInvalid
		}
		// T3's terminal Effect.map over parallel agent results. Keep only
		// presentation literals. No reply or executable expression is stored.
		if s.OutputFields != nil && (i != len(in.Steps)-1 || s.OutputJoin != nil || !validOutputFields(s.OutputFields, s.Branch)) {
			return SpaceWorkflowRun{}, ErrSpaceInvalid
		}
		if s.OutputJoin != nil {
			if i != len(in.Steps)-1 || s.Branch < 2 || len(s.OutputJoin) != s.Branch+1 {
				return SpaceWorkflowRun{}, ErrSpaceInvalid
			}
			budget := 4096
			for _, part := range s.OutputJoin {
				budget -= len(part)
				if budget < 0 || strings.ContainsRune(part, 0) {
					return SpaceWorkflowRun{}, ErrSpaceInvalid
				}
			}
		}
		ids[id] = true
		run.Steps = append(run.Steps, WorkflowStep{ID: id, Branch: s.Branch, Name: s.Name, Prompt: s.Prompt, NeedsReview: s.NeedsReview, TimeoutMS: s.TimeoutMS, Status: "pending", OutputJoin: slices.Clone(s.OutputJoin), OutputFields: slices.Clone(s.OutputFields)})
	}
	if !validWorkflowBranches(run.Steps) || (run.Target == "" && timedWorkflow(run.Steps)) {
		return SpaceWorkflowRun{}, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentQueueTargetTx(ctx, tx, userID, "", run.Target, false); err != nil {
			return err
		}
		if key != "" {
			previous, found, err := existingWorkflowTx(ctx, tx, run)
			if err != nil {
				return err
			}
			if found {
				run = previous
				return nil
			}
		}
		if err := db.createWorkflowThreadsTx(ctx, tx, &run); err != nil {
			return err
		}
		if err := db.dispatchWorkflowTx(ctx, tx, &run, ""); err != nil {
			return err
		}
		steps, approval := workflowPayload(run)
		_, err := tx.ExecContext(ctx, `INSERT INTO space_workflow_runs(id,space_id,conversation_id,workflow_id,workflow_name,status,thread_id,steps_json,pending_approval_json,created_by,started_at,target_device_id) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,$11,$12)`,
			run.ID, spaceID, in.ConversationID, in.WorkflowID, name, run.Status, run.ThreadID, steps, approval, userID, run.StartedAt, run.Target)
		return err
	})
	if err != nil {
		return SpaceWorkflowRun{}, err
	}
	return run, nil
}

func (db *Database) RespondSpaceWorkflowApproval(ctx context.Context, userID, spaceID, runID string, approved bool, stepIDs ...string) (SpaceWorkflowRun, error) {
	stepID := ""
	if len(stepIDs) > 0 {
		stepID = stepIDs[0]
	}
	return db.RespondSpaceWorkflowStep(ctx, userID, spaceID, runID, approved, stepID, "")
}

func (db *Database) RespondSpaceWorkflowStep(ctx context.Context, userID, spaceID, runID string, approved bool, stepID, threadID string) (SpaceWorkflowRun, error) {
	var run SpaceWorkflowRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		run, err = scanWorkflowRun(tx.QueryRowContext(ctx, workflowRunSelect+` WHERE id=$1 AND space_id=$2 AND created_by=$3 FOR UPDATE`, runID, spaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkflowRunNotFound
		}
		if err != nil {
			return err
		}
		if err = workflowAccessTx(ctx, tx, run, true); err != nil {
			return err
		}
		pending := run.PendingApproval
		if run.Status != "waiting_approval" || pending == nil || pending.StepID == "" {
			return ErrWorkflowApprovalState
		}
		run.PendingApproval = nil
		if threadID != pending.ThreadID || (stepID != pending.StepID && (len(run.Steps) != 1 || stepID != "")) {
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

func (db *Database) CancelSpaceWorkflowRun(ctx context.Context, userID, spaceID, runID string) (SpaceWorkflowRun, error) {
	var run SpaceWorkflowRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		run, err = scanWorkflowRun(tx.QueryRowContext(ctx, workflowRunSelect+` WHERE id=$1 AND space_id=$2 AND created_by=$3 FOR UPDATE`, runID, spaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkflowRunNotFound
		}
		if err != nil {
			return err
		}
		if err = workflowAccessTx(ctx, tx, run, true); err != nil {
			return err
		}
		if run.Status == "cancelled" || run.Status == "completed" || run.Status == "failed" {
			return ErrWorkflowApprovalState
		}
		now := time.Now().UTC()
		run.Status = "cancelled"
		run.PendingApproval = nil
		run.FinishedAt = &now
		for i, s := range run.Steps {
			if s.Status == "pending" || s.Status == "waiting_approval" || s.Status == "queued" {
				run.Steps[i].Status = "cancelled"
				run.Steps[i].FinishedAt = &now
				if s.QueueNonce != "" {
					if _, err = tx.ExecContext(ctx, `DELETE FROM space_agent_queue WHERE space_id=$1 AND sender_user_id=$2 AND client_nonce=$3`, spaceID, userID, s.QueueNonce); err != nil {
						return err
					}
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
