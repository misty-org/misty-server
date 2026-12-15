package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/lib/pq"
)

// DecisionID is allocated when the request is checkpointed and reused on
// every delivery attempt. Never include the encrypted payload in status events.
type AgentDecision struct {
	ID                        string          `json:"decision_id"`
	ThreadID                  string          `json:"thread_id"`
	ActorID                   string          `json:"by_user_id"`
	MessageID                 string          `json:"message_id"`
	InvocationID              string          `json:"invocation_id"`
	RequestID                 string          `json:"request_id"`
	ClientNonce               string          `json:"client_nonce,omitempty"`
	State                     string          `json:"state"`
	Outcome                   string          `json:"outcome,omitempty"`
	ExpiresAtMS               int64           `json:"expires_at_ms"`
	Decision                  json.RawMessage `json:"decision,omitempty"`
	ConnectionID              string          `json:"-"`
	turnID, scope, actionHash string
}

const decisionColumns = `id,thread_id,actor_id,message_id,invocation_id,request_id,client_nonce,state,connection_id,turn_id,session_scope,action_hash,decision,floor(extract(epoch from expires_at)*1000)::bigint`

func (db *Database) scanAgentDecision(row *sql.Row) (AgentDecision, error) {
	var a AgentDecision
	var sealed []byte
	err := row.Scan(&a.ID, &a.ThreadID, &a.ActorID, &a.MessageID, &a.InvocationID, &a.RequestID, &a.ClientNonce, &a.State, &a.ConnectionID, &a.turnID, &a.scope, &a.actionHash, &sealed, &a.ExpiresAtMS)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrAgentRequestStale
	}
	if err != nil {
		return a, err
	}
	a.Decision, err = db.openAtRest("space_agent_requests", "decision", a.ID, sealed)
	return a, err
}

func (req storedRequest) allows(decision json.RawMessage) bool {
	var value struct {
		Kind, Decision, Note string
		Answer               json.RawMessage
	}
	if len(decision) > 16<<10 || json.Unmarshal(decision, &value) != nil {
		return false
	}
	if req.Type != "input_request" {
		if value.Kind != "" || value.Answer != nil {
			return false
		}
		switch value.Decision {
		case "allow_once":
			return value.Note == "" && (req.Action == nil || req.validAction())
		case "deny", "cancel":
			return value.Note == ""
		case "deny_with_note":
			return strings.TrimSpace(value.Note) != ""
		case "allow_always", "allow_thread":
			return req.Type == "approval_request" && req.Action == nil && value.Note == ""
		}
		return false
	}
	if value.Kind != "input" || value.Decision != "" || value.Note != "" {
		return false
	}
	if string(value.Answer) == "null" {
		return true
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(value.Answer, &entries) != nil || len(entries) == 0 {
		return false
	}
	for _, q := range req.Questions {
		data, ok := entries[q.Question]
		if !ok {
			continue
		}
		delete(entries, q.Question)
		var selections []string
		if len(data) > 0 && data[0] == '"' {
			var single string
			if json.Unmarshal(data, &single) != nil {
				return false
			}
			selections = []string{single}
		} else if json.Unmarshal(data, &selections) != nil || len(selections) == 0 || (!q.Multiple && len(selections) > 1) {
			return false
		}
		for _, s := range selections {
			if strings.TrimSpace(s) == "" {
				return false
			}
			if len(q.Options) == 0 || q.FreeText {
				continue
			}
			valid := false
			for _, o := range q.Options {
				if s == o.ID || s == o.Label {
					valid = true
					break
				}
			}
			if !valid {
				return false
			}
		}
	}
	return len(entries) == 0
}

// Revalidate the exact saved action under the current grant, before accepting
// an answer and on every retry. The lease must still point to the same prompt.
func (db *Database) validateAgentDecisionTx(ctx context.Context, tx *sql.Tx, a AgentDecision, ch *agentChannel, l *agentLease) error {
	if l.messageID != a.MessageID || l.connectionID != a.ConnectionID || l.turnID.String != a.turnID || l.scope != a.scope {
		return ErrAgentRequestStale
	}
	scope, err := agentSessionScopeTx(ctx, tx, ch, a.ActorID, a.ThreadID)
	if err != nil {
		return err
	}
	if scope != a.scope {
		return ErrAgentRequestStale
	}
	msg, err := db.scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages WHERE id=$1 AND thread_id=$2`, a.turnID, a.ThreadID))
	if err != nil {
		return err
	}
	invocation, waiting, err := waitingRequests(msg.Body)
	if err != nil {
		return err
	}
	req, ok := waiting[a.RequestID]
	if !ok || invocation != a.InvocationID || req.digest != a.actionHash {
		return ErrAgentRequestStale
	}
	if !req.allows(a.Decision) {
		return ErrSpaceInvalid
	}
	return nil
}

func (db *Database) DecideAgentRequest(ctx context.Context, actor, thread, invocation, request, nonce string, decision json.RawMessage) (AgentDecision, error) {
	var result AgentDecision
	if invocation == "" || len(invocation) > 256 || request == "" || len(request) > 256 || len(nonce) > 128 || strings.ContainsRune(invocation+request+nonce, 0) {
		return result, ErrAgentRequestStale
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ch, l, err := controlLeaseTx(ctx, tx, actor, thread, false)
		if err != nil {
			return err
		}
		a, err := db.scanAgentDecision(tx.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM space_agent_requests WHERE thread_id=$1 AND invocation_id=$2 AND request_id=$3 AND actor_id=$4 AND (state NOT IN ('pending','answered') OR expires_at>clock_timestamp()) FOR UPDATE`, thread, invocation, request, actor))
		if err != nil {
			return err
		}
		if a.MessageID != l.messageID || a.ConnectionID != l.connectionID {
			return ErrAgentRequestStale
		}
		switch a.State {
		case "answered", "delivered":
			if !bytes.Equal(a.Decision, decision) {
				return ErrAgentAnswered
			}
			result = a
			return nil
		case "unknown_outcome":
			return ErrAgentOutcomeUnknown
		case "pending":
		default:
			return ErrAgentRequestStale
		}
		a.Decision, a.ClientNonce, a.State = decision, nonce, "answered"
		if err := db.validateAgentDecisionTx(ctx, tx, a, ch, l); err != nil {
			return err
		}
		encrypted, err := db.sealAtRest("space_agent_requests", "decision", a.ID, decision)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `UPDATE space_agent_requests SET decision=$2,client_nonce=$3,state='answered',answered_at=clock_timestamp(),next_attempt=now(),
            expires_at=LEAST(expires_at,clock_timestamp()+interval '60 seconds')
            WHERE id=$1 AND expires_at>clock_timestamp() RETURNING floor(extract(epoch from expires_at)*1000)::bigint`, a.ID, encrypted, nonce).Scan(&a.ExpiresAtMS)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAgentRequestStale
		}
		if err != nil {
			return err
		}
		result = a
		var more bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_requests WHERE turn_id=$1 AND state='pending' AND expires_at>clock_timestamp())`, a.turnID).Scan(&more); err != nil {
			return err
		}
		if more {
			return nil
		}
		return setRunStateTx(ctx, tx, &AgentRunStateChange{ThreadID: thread, SpaceID: ch.spaceID, ConversationID: ch.conversationID, UserID: actor, State: AgentRunWorking}, a.ConnectionID)
	})
	return result, err
}

// Scan only due deliveries for leases held by this realtime server. Sending
// nodes may be different from the machine hosting the recipient's connection.
func (db *Database) DueAgentAnswers(ctx context.Context, instance string) ([]string, error) {
	var ids []string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_realtime_relay WHERE expires_at<=now()`); err != nil {
			return err
		}
		ids, err = idsTx(ctx, tx, `SELECT id FROM space_agent_requests WHERE state='answered' AND expires_at>clock_timestamp() AND next_attempt<=now() AND split_part(connection_id,'.',1)=$1 ORDER BY next_attempt LIMIT 64`, instance)
		return err
	})
	return ids, err
}

func (db *Database) TakeAgentAnswer(ctx context.Context, id string) (AgentDecision, error) {
	var result AgentDecision
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var thread, actor string
		err := tx.QueryRowContext(ctx, `SELECT thread_id,actor_id FROM space_agent_requests WHERE id=$1 AND state='answered' AND expires_at>clock_timestamp() AND next_attempt<=now()`, id).Scan(&thread, &actor)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ch, l, err := controlLeaseTx(ctx, tx, actor, thread, false)
		if err == nil {
			var a AgentDecision
			a, err = db.scanAgentDecision(tx.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM space_agent_requests WHERE id=$1 AND state='answered' AND expires_at>clock_timestamp() AND next_attempt<=now() FOR UPDATE`, id))
			if errors.Is(err, ErrAgentRequestStale) {
				return nil
			}
			if err == nil {
				err = db.validateAgentDecisionTx(ctx, tx, a, ch, l)
			}
			if err == nil {
				update, err := tx.ExecContext(ctx, `UPDATE space_agent_requests SET attempted_at=COALESCE(attempted_at,clock_timestamp()),next_attempt=now()+interval '5 seconds'
                    WHERE id=$1 AND expires_at>clock_timestamp()`, id)
				if err != nil {
					return err
				}
				count, err := update.RowsAffected()
				if count == 1 {
					result = a
				}
				return err
			}
		}
		if errors.Is(err, ErrAgentRequestStale) || errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrAgentProjectMember) || errors.Is(err, ErrAgentOtherDevice) || errors.Is(err, ErrAgentNotRunner) {
			_, err = tx.ExecContext(ctx, `UPDATE space_agent_requests SET state='unknown_outcome',next_attempt=NULL WHERE id=$1 AND state='answered'`, id)
		}
		return err
	})
	return result, err
}

func (db *Database) AcknowledgeAgentAnswer(ctx context.Context, user, connection, thread, message, request, id string) (AgentDecision, error) {
	var result AgentDecision
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		space, channel, err := agentThreadPlaceTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, true)
		if err != nil {
			return err
		}
		a, err := db.scanAgentDecision(tx.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM space_agent_requests WHERE id=$1 AND thread_id=$2 AND message_id=$3 AND actor_id=$4 AND request_id=$5 AND attempted_at IS NOT NULL FOR UPDATE`, id, thread, message, user, request))
		if err != nil {
			return err
		}
		if a.ConnectionID != connection {
			return ErrSpaceForbidden
		}
		result = a
		if a.State == "delivered" {
			return nil
		}
		if a.State != "answered" && a.State != "unknown_outcome" {
			return ErrAgentRequestStale
		}
		if _, err = tx.ExecContext(ctx, `UPDATE space_agent_requests SET state='delivered',delivered_at=now(),next_attempt=NULL WHERE id=$1`, id); err != nil {
			return err
		}
		result.State = "delivered"
		return recordAgentThreadEventTx(ctx, tx, ch, user, "agent_thread.answer_delivered", thread, map[string]any{"user_id": user, "turn_id": a.turnID})
	})
	return result, err
}

// Receipt reduces a private answer to a fixed vocabulary for the actor's devices.
// Delivery confirms that the host received it, not that a command succeeded.
func (a AgentDecision) Receipt() AgentDecision {
	raw := a.Decision
	a.Decision, a.Outcome = nil, ""
	var value struct{ Kind, Decision string }
	if a.State != "delivered" || json.Unmarshal(raw, &value) != nil {
		return a
	}
	if value.Kind == "input" {
		a.Outcome = "input"
		return a
	}
	switch value.Decision {
	case "allow_once", "allow_thread", "allow_always", "deny", "cancel":
		a.Outcome = value.Decision
	case "deny_with_note":
		a.Outcome = "deny"
	}
	return a
}

// Project only receipts on the requesting actor's own turns. The encrypted
// decision and host connection never reach readers of the shared transcript.
func (db *Database) loadAgentAnswerStatusesTx(ctx context.Context, tx *sql.Tx, user, thread string, messages []AgentThreadMessage) error {
	byID := make(map[string]*AgentThreadMessage)
	var ids []string
	for i := range messages {
		m := &messages[i]
		if m.Kind == "agent" && m.SenderUserID == user {
			byID[m.ID] = m
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,thread_id,actor_id,message_id,invocation_id,request_id,client_nonce,
 CASE WHEN state='pending' AND expires_at<=clock_timestamp() THEN 'expired'
      WHEN state='answered' AND expires_at<=clock_timestamp() THEN CASE WHEN attempted_at IS NULL THEN 'expired' ELSE 'unknown_outcome' END
      ELSE state END,turn_id,CASE WHEN state='delivered' THEN decision END,floor(extract(epoch from expires_at)*1000)::bigint
 FROM space_agent_requests WHERE actor_id=$1 AND thread_id=$2 AND turn_id=ANY($3::text[]) ORDER BY created_at,id`, user, thread, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a AgentDecision
		var sealed []byte
		if err := rows.Scan(&a.ID, &a.ThreadID, &a.ActorID, &a.MessageID, &a.InvocationID, &a.RequestID, &a.ClientNonce, &a.State, &a.turnID, &sealed, &a.ExpiresAtMS); err != nil {
			return err
		}
		if len(sealed) != 0 {
			raw, err := db.openAtRest("space_agent_requests", "decision", a.ID, sealed)
			if err != nil {
				return err
			}
			a.Decision = raw
		}
		m := byID[a.turnID]
		m.AnswerStatuses = append(m.AnswerStatuses, a.Receipt())
	}
	return rows.Err()
}
