// Adapts T3 Code QueuedRunsControl.tsx (3230a8a3, MIT © 2026 T3 Tools Inc.).
// This transaction never runs a model. It converts one explicitly reviewed
// private prompt into a recoverable comment, retaining its original nonce.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

type AgentQueueSteer struct {
	AgentQueueEdit
	ConnectionID string `json:"connection_id"`
	MessageID    string `json:"message_id"`
}

// Only plain interactive prompts qualify. Reject task, workflow, attachment
// and future structured payloads instead of silently dropping their context.
func steerablePrompt(raw json.RawMessage) bool {
	var body struct {
		V    int    `json:"v"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &body) != nil || body.V != 1 || strings.TrimSpace(body.Text) == "" || strings.HasPrefix(strings.TrimSpace(body.Text), "/") {
		return false
	}
	canonical, err := json.Marshal(body)
	return err == nil && sameQueueBody(raw, canonical)
}

func (db *Database) TakeQueuedSteering(ctx context.Context, user, space, conversation, thread, entryID, session, device string, in AgentQueueSteer, connections AgentConnections) (*AgentThreadMessage, error) {
	if !in.valid() || in.MessageID == "" || in.ConnectionID == "" || entryID == "" {
		return nil, ErrSpaceInvalid
	}
	if session == "" || device == "" || mentionThread(thread) {
		return nil, ErrSpaceForbidden
	}
	var saved *AgentThreadMessage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same thread lock serializes claim, stop, lease release and reorder.
		channel, lease, err := controlLeaseTx(ctx, tx, user, thread, false)
		if err != nil {
			return err
		}
		if channel.spaceID != space || channel.conversationID != conversation || !channel.canComment {
			return ErrSpaceForbidden
		}
		if lease.connectionID != in.ConnectionID || lease.messageID != in.MessageID || lease.device.String != device || lease.host || lease.importing || lease.moving {
			return ErrAgentRequestStale
		}
		if connections == nil || !connections.Live(user, in.ConnectionID) {
			return ErrAgentNotRunner
		}
		if err := privateWorkflowChannelTx(ctx, tx, &SpaceWorkflowRun{SpaceID: space, ConversationID: conversation, CreatedBy: user}); err != nil {
			return err
		}
		readers, err := agentThreadReadersTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		if len(readers) != 1 || readers[0] != user {
			return ErrSpaceForbidden
		}
		var local bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM sessions s JOIN device_presence p ON p.user_id=s.user_id AND p.device_id=s.device_id
   JOIN account_devices d ON d.user_id=s.user_id AND d.device_id=s.device_id
   WHERE s.user_id=$1 AND s.token_hash=$2 AND s.device_id=$3 AND s.client=$4 AND s.expires_at>clock_timestamp()
   AND p.connection_id=$5 AND p.role='app' AND d.platform IN ('macos','windows','linux'))`, user, session, device, SessionClientDesktop, in.ConnectionID).Scan(&local); err != nil {
			return err
		}
		if !local {
			return ErrSpaceForbidden
		}
		head, err := queueHeadTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		if head != entryID {
			return ErrAgentNotNext
		}
		entry, err := db.ownAgentQueueEntryTx(ctx, tx, thread, entryID, user)
		if err != nil {
			return err
		}
		if err := in.AgentQueueEdit.check(entry); err != nil {
			return err
		}
		if entry.workflowTimed || entry.HostOnly || entry.Target != nil || entry.TargetUserID != nil || entry.Refused != nil || entry.scope == "" || entry.scope != lease.scope || !steerablePrompt(entry.Body) {
			return ErrAgentRequestStale
		}
		prompt, err := db.scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages WHERE id=$1 AND thread_id=$2`, lease.messageID, thread))
		if err != nil {
			return err
		}
		if prompt.Kind != "person" || !steerablePrompt(prompt.Body) {
			return ErrAgentRequestStale
		}
		// Recheck expiry at consumption. If the response is lost, a retry cannot
		// dispatch a second turn or consume the successor at the same position.
		result, err := tx.ExecContext(ctx, `DELETE FROM space_agent_queue WHERE id=$1 AND thread_id=$2 AND edit_hold_id=$3 AND edit_hold_until>clock_timestamp()
    AND (NOT target_pinned OR local_steer_prompt_id=$4)`, entryID, thread, in.EditID, lease.messageID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrAgentRequestStale
		}
		saved = &AgentThreadMessage{SenderUserID: user, Kind: "comment", Body: entry.Body, ClientNonce: entry.ClientNonce}
		if err := db.insertAgentMessageTx(ctx, tx, channel, thread, saved); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, user, "agent_thread.queue_changed", thread, nil)
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}
