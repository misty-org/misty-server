package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

var (
	ErrAgentRequestStale   = errors.New("that agent request is no longer pending")
	ErrAgentAnswered       = errors.New("a different answer has already been recorded")
	ErrAgentOutcomeUnknown = errors.New("delivery of the previous answer could not be confirmed")
)

func agentDigest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// Scope changes when the agent definition, membership, effective permissions
// or destination changes. The native host also checks engine, device and folder.
func agentSessionScopeTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, userID, threadID string) (string, error) {
	readers, err := agentThreadReadersTx(ctx, tx, threadID)
	if err != nil {
		return "", err
	}
	return agentScopeForReadersTx(ctx, tx, ch, userID, threadID, readers)
}

func agentScopeForReadersTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, userID, threadID string, readers []string) (string, error) {
	e, err := agentEnvironmentTx(ctx, tx, ch, userID, threadID)
	if err != nil {
		return "", err
	}
	if !e.CanRun {
		return "", ErrAgentRequestStale
	}
	if personalChannel(ch.conversationID) {
		return agentDigest([]any{"personal", ch.spaceID, threadID, userID, e}), nil
	}
	if mentionThread(threadID) {
		permissions, err := messagePermissionsTx(ctx, tx, userID, ch.spaceID, textChannel(ch.spaceID, ch.conversationID))
		if err != nil {
			return "", err
		}
		return agentDigest([]any{e, userID, readers, permissions}), nil
	}
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, ch.spaceID, ch.conversationID)
	if err != nil {
		return "", err
	}
	var definition string
	if err = tx.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM space_conversations c
 JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
 WHERE c.id=$1 AND c.space_id=$2`, ch.conversationID, ch.spaceID).Scan(&definition); err != nil {
		return "", err
	}
	return agentDigest([]any{ch.spaceID, ch.conversationID, ch.projectID, threadID, userID, readers, permissions, definition, e.Revision, e.State, e.Bindings}), nil
}

type storedRequest struct {
	Type, Status, RequestID, TargetItem, Kind, ID string
	Action                                        json.RawMessage
	Answer, Answers                               json.RawMessage
	Review                                        struct{ State, RequestID string }
	Questions                                     []struct {
		Question           string
		Multiple, FreeText bool
		Options            []struct{ ID, Label string }
	}
	digest string
}

func waitingRequests(body json.RawMessage) (string, map[string]storedRequest, error) {
	var snapshot struct {
		V            int
		InvocationID string
		Done         bool
		Items        []json.RawMessage
	}
	if json.Unmarshal(body, &snapshot) != nil || snapshot.V != 2 || snapshot.Done {
		return "", nil, nil
	}
	ids := map[string]json.RawMessage{}
	pending := map[string]storedRequest{}
	for _, raw := range snapshot.Items {
		var header struct{ ID string }
		if json.Unmarshal(raw, &header) != nil {
			return "", nil, ErrSpaceInvalid
		}
		if header.ID != "" {
			if _, exists := ids[header.ID]; exists {
				return "", nil, ErrSpaceInvalid
			}
			ids[header.ID] = raw
		}
	}
	for _, raw := range snapshot.Items {
		var item storedRequest
		if json.Unmarshal(raw, &item) != nil {
			return "", nil, ErrSpaceInvalid
		}
		switch item.Type {
		case "proposed_plan":
			if item.Review.State != "waiting" {
				continue
			}
			item.RequestID = item.Review.RequestID
		case "approval_request", "input_request":
			if item.Status != "waiting" || answered(item.Answer) || answered(item.Answers) {
				continue
			}
		default:
			continue
		}
		if item.RequestID == "" || len(item.RequestID) > 256 || len(snapshot.InvocationID) > 256 || strings.ContainsRune(item.RequestID, 0) {
			return "", nil, ErrSpaceInvalid
		}
		if _, exists := pending[item.RequestID]; exists {
			return "", nil, ErrSpaceInvalid
		}
		if item.TargetItem != "" && (ids[item.TargetItem] == nil || item.TargetItem == item.ID) {
			return "", nil, ErrSpaceInvalid
		}
		item.digest = agentDigest([]json.RawMessage{raw, ids[item.TargetItem]})
		pending[item.RequestID] = item
	}
	return snapshot.InvocationID, pending, nil
}

func answered(v json.RawMessage) bool { return len(v) > 0 && string(v) != "null" }

func retireAgentRequestsTx(ctx context.Context, tx *sql.Tx, threadID, terminal string) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_agent_requests SET state=CASE WHEN state='answered' THEN 'unknown_outcome' ELSE $2 END,next_attempt=NULL
 WHERE thread_id=$1 AND state IN ('pending','answered')`, threadID, terminal)
	return err
}

// The lease's own turn is authoritative. A newer inline human comment cannot
// hide this request, establish a new one, or change the action being approved.
func checkpointRequestsTx(ctx context.Context, tx *sql.Tx, threadID, turnID string, lease *agentLease, in AgentTurn) (string, error) {
	if in.Done || lease.stoppedBy.Valid {
		return AgentRunWorking, nil
	}
	invocation, waiting, err := waitingRequests(in.Body)
	if err != nil {
		return "", err
	}
	state := AgentRunWorking
	ids := make([]string, 0, len(waiting))
	for id, item := range waiting {
		ids = append(ids, id)
		if invocation == "" || lease.scope == "" {
			continue
		}
		// Reusing a request identifier for a different action invalidates the
		// original rather than authorizing the new action with an old decision.
		var status string
		err = tx.QueryRowContext(ctx, `INSERT INTO space_agent_requests AS r
    (id,thread_id,turn_id,message_id,connection_id,actor_id,invocation_id,request_id,request_kind,action_hash,session_scope,state)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'pending')
    ON CONFLICT(turn_id,request_id) DO UPDATE SET state=CASE
      WHEN r.expires_at<=clock_timestamp() AND r.state='pending' THEN 'expired'
      WHEN r.action_hash=excluded.action_hash AND r.invocation_id=excluded.invocation_id THEN r.state
      WHEN r.state='pending' THEN 'revoked'
      WHEN r.state='answered' THEN 'unknown_outcome' ELSE r.state END RETURNING state`,
			uuid.NewString(), threadID, turnID, lease.messageID, lease.connectionID, lease.userID, invocation, id, item.Type, item.digest, lease.scope).Scan(&status)
		if err != nil {
			return "", err
		}
		if status == "pending" {
			if item.Type != "input_request" {
				state = AgentRunApproval
			} else if state == AgentRunWorking {
				state = AgentRunInput
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE space_agent_requests SET state=CASE WHEN state='pending' THEN 'expired' ELSE 'unknown_outcome' END,next_attempt=NULL
 WHERE turn_id=$1 AND state IN ('pending','answered') AND request_id<>ALL($2::text[])`, turnID, pq.Array(ids))
	return state, err
}
