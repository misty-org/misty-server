package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

type AgentDestination struct {
	ConversationID      string `json:"conversation_id"`
	ChannelName         string `json:"channel_name"`
	ThreadID            string `json:"thread_id"`
	ThreadTitle         string `json:"thread_title"`
	AgentID             string `json:"agent_id"`
	AgentName           string `json:"agent_name"`
	EnvironmentRevision int64  `json:"environment_revision"`
}
type AgentHandoffInput struct {
	SourceConversationID string   `json:"source_conversation_id"`
	SourceThreadID       string   `json:"source_thread_id"`
	SelectedIDs          []string `json:"selected_message_ids"`
	Prompt               string   `json:"text"`
	Reviewed             bool     `json:"reviewed"`
	Confirmation         string   `json:"confirmation"`
	TargetDeviceID       string   `json:"target_device_id"`
	EnvironmentRevision  int64    `json:"environment_revision"`
	ClientNonce          string   `json:"client_nonce"`
}
type AgentHandoffResult struct {
	*AgentSent
	Text         string `json:"text,omitempty"`
	Confirmation string `json:"confirmation,omitempty"`
}

func handoffSourceTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string) ([]string, error) {
	if channel == "" && thread == "" {
		if err := requireSpacePermissionTx(ctx, tx, user, space, PermissionMessagesRead); err != nil {
			return nil, err
		}
		return idsTx(ctx, tx, `SELECT sm.user_id FROM space_members sm WHERE sm.space_id=$1 AND (`+readsGeneralSQL+`) ORDER BY 1`, space)
	}
	if channel == "" || personalChannel(channel) || mentionThread(thread) {
		return nil, ErrSpaceForbidden
	}
	permissions, kind, err := channelPermissionsTx(ctx, tx, user, space, channel)
	if err != nil {
		return nil, err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return nil, ErrSpaceNotFound
	}
	if thread != "" {
		ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, false)
		if err != nil {
			return nil, err
		}
		if !ch.canSend {
			return nil, ErrSpaceForbidden
		}
	} else if kind != ChannelKindText {
		return nil, ErrSpaceForbidden
	}
	rows, err := tx.QueryContext(ctx, `SELECT sm.user_id FROM space_conversations c JOIN space_members sm ON sm.space_id=c.space_id
 WHERE c.space_id=$1 AND c.id=$2 AND c.audience='space' AND misty_can_read_space_conversation(c.id,sm.user_id) ORDER BY 1`, space, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var readers []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		readers = append(readers, id)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if !slices.Contains(readers, user) {
		return nil, ErrSpaceForbidden
	}
	return readers, nil
}
func handoffTargetTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string, sourceReaders []string, lock bool) (AgentEnvironment, error) {
	var e AgentEnvironment
	if personalChannel(channel) || mentionThread(thread) {
		return e, ErrSpaceForbidden
	}
	ch, t, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, lock)
	if err != nil {
		return e, err
	}
	if t.importing || !ch.canSend {
		return e, ErrSpaceForbidden
	}
	var shared bool
	if err = tx.QueryRowContext(ctx, `SELECT audience='space' FROM space_conversations WHERE space_id=$1 AND id=$2`, space, channel).Scan(&shared); err != nil {
		return e, err
	}
	if !shared {
		return e, ErrSpaceForbidden
	}
	e, err = agentEnvironmentTx(ctx, tx, ch, user, thread)
	if err != nil {
		return e, err
	}
	if e.State != "enforced" || !e.CanRun {
		return e, ErrSpaceForbidden
	}
	readers, err := agentThreadReadersTx(ctx, tx, thread)
	if err != nil {
		return e, err
	}
	for _, reader := range readers {
		if _, ok := slices.BinarySearch(sourceReaders, reader); !ok {
			return e, ErrSpaceForbidden
		}
	}
	return e, nil
}

func (db *Database) AgentDestinations(ctx context.Context, user, space, source, sourceThread string) ([]AgentDestination, error) {
	out := []AgentDestination{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		readers, err := handoffSourceTx(ctx, tx, user, space, source, sourceThread)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id,c.title,t.id,COALESCE(t.title,''),a.agent_id,a.agent_name,g.revision
 FROM space_agent_threads t JOIN space_conversations c ON c.id=t.channel_id AND c.space_id=t.space_id
 JOIN space_agent_environments g ON g.thread_id=t.id AND g.enabled
 JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
 WHERE c.space_id=$1 AND c.audience='space' AND c.kind='agent' AND t.id<>$2 AND misty_can_read_space_conversation(c.id,$3)
 ORDER BY t.updated_at DESC,t.id LIMIT 100`, space, sourceThread, user)
		if err != nil {
			return err
		}
		var candidates []AgentDestination
		for rows.Next() {
			var d AgentDestination
			if err = rows.Scan(&d.ConversationID, &d.ChannelName, &d.ThreadID, &d.ThreadTitle, &d.AgentID, &d.AgentName, &d.EnvironmentRevision); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, d)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		for _, d := range candidates {
			e, err := handoffTargetTx(ctx, tx, user, space, d.ConversationID, d.ThreadID, readers, false)
			if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if d.EnvironmentRevision == e.Revision && e.AgentID == d.AgentID {
				out = append(out, d)
			}
		}
		return nil
	})
	return out, err
}

func (db *Database) handoffTextTx(ctx context.Context, tx *sql.Tx, space string, in AgentHandoffInput) (string, error) {
	if len(in.SelectedIDs) == 0 {
		return "", ErrSpaceInvalid
	}
	return quotedSelection(in.Prompt, in.SelectedIDs, "", func(id string) (string, error) {
		if in.SourceThreadID == "" {
			return plainMessageTx(ctx, tx, space, in.SourceConversationID, id, "", "")
		}
		m, err := db.scanAgentMessage(tx.QueryRowContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages
 WHERE thread_id=$1 AND id=$2 FOR SHARE`, in.SourceThreadID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrSpaceNotFound
		}
		if err != nil {
			return "", err
		}
		var s string
		switch m.Kind {
		case "agent":
			if m.StoppedBy == nil {
				s = completedAgentText(m.Body)
			}
		case "person", "comment":
			var body struct{ Text string }
			if json.Unmarshal(m.Body, &body) == nil {
				s = strings.TrimSpace(body.Text)
			}
		}
		if s == "" {
			return "", ErrSpaceInvalid
		}
		return s, nil
	})
}

// Only previewed plaintext crosses a boundary. Bind the short-lived receipt
// to both audiences, the initiating user, the precise grant and message IDs.
// Re-fetch and re-authorize before the in-transaction enqueue.
func (db *Database) HandoffAgent(ctx context.Context, user, space, channel, thread string, in AgentHandoffInput, conns AgentConnections) (AgentHandoffResult, error) {
	var out AgentHandoffResult
	if in.SourceThreadID == thread || in.EnvironmentRevision < 1 {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		readers, err := handoffSourceTx(ctx, tx, user, space, in.SourceConversationID, in.SourceThreadID)
		if err != nil {
			return err
		}
		e, err := handoffTargetTx(ctx, tx, user, space, channel, thread, readers, true)
		if err != nil {
			return err
		}
		if e.Revision != in.EnvironmentRevision {
			return ErrAgentRequestStale
		}
		text, err := db.handoffTextTx(ctx, tx, space, in)
		if err != nil {
			return err
		}
		digest := agentDigest([]any{user, space, channel, thread, in.SourceConversationID, in.SourceThreadID, in.SelectedIDs, in.Prompt, text, e, readers})
		key, err := db.dataAtRest()
		if err != nil {
			return err
		}
		if !in.Reviewed {
			sealed, err := key.Seal("handoff", "review", digest, []byte(strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)))
			if err != nil {
				return err
			}
			out.Text = text
			out.Confirmation = base64.RawURLEncoding.EncodeToString(sealed)
			return nil
		}
		raw, err := base64.RawURLEncoding.DecodeString(in.Confirmation)
		if err != nil {
			return ErrAgentRequestStale
		}
		opened, err := key.Open("handoff", "review", digest, raw)
		if err != nil {
			return ErrAgentRequestStale
		}
		expiry, err := strconv.ParseInt(string(opened), 10, 64)
		if err != nil || expiry <= time.Now().Unix() {
			return ErrAgentRequestStale
		}
		body, _ := json.Marshal(map[string]any{"v": 1, "text": text})
		send := AgentSend{Target: in.TargetDeviceID, HostOnly: true, EnvironmentRevision: e.Revision, ClientNonce: in.ClientNonce, Body: body}
		out.AgentSent = &AgentSent{}
		return db.sendAgentThreadMessageTx(ctx, tx, user, space, channel, thread, send, conns, out.AgentSent)
	})
	return out, err
}
