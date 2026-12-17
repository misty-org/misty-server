package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"
	"strings"

	"github.com/google/uuid"
)

type MentionAgentInput struct {
	AgentID        string   `json:"agent_id"`
	TargetDeviceID string   `json:"target_device_id"`
	ClientNonce    string   `json:"client_nonce"`
	SelectedIDs    []string `json:"selected_message_ids"`
}
type MentionAgentRun struct {
	AgentSent
	ThreadID            string `json:"thread_id"`
	EnvironmentRevision int64  `json:"environment_revision"`
}

func mentionThread(thread string) bool { return strings.HasPrefix(thread, "agent_mention_") }

func textChannel(space, channel string) string {
	if channel == "general_"+space {
		return ""
	}
	return channel
}

// Match memberAccessTx, including the legacy default in a Space without
// an everyone role. Used for both the scoped audience and reviewed handoff.
const readsGeneralSQL = `sm.role='owner' OR NOT EXISTS (
    SELECT FROM space_roles r WHERE r.space_id=sm.space_id AND r.is_default)
 OR EXISTS(SELECT FROM space_roles r WHERE r.space_id=sm.space_id
 AND ('administrator'=ANY(r.permissions) OR 'messages.read'=ANY(r.permissions))
 AND (r.is_default OR EXISTS(SELECT FROM space_member_roles mr
 WHERE mr.space_id=sm.space_id AND mr.user_id=sm.user_id AND mr.role_id=r.id)))`

// Text channels never become agent channels. The actor's existing message
// opens one supervised turn, with no mutable grants or reusable history.
func mentionChannelTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string) (*agentChannel, error) {
	permissions, err := messagePermissionsTx(ctx, tx, user, space, textChannel(space, channel))
	if err != nil {
		return nil, err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return nil, ErrSpaceNotFound
	}
	ch := &agentChannel{spaceID: space, conversationID: channel}
	var actor bool
	err = tx.QueryRowContext(ctx, `SELECT m.actor_id=$1,COALESCE(a.project_id,''),COALESCE(`+agentProjectOutsiderSQL("a.project_id", "$1")+`,false)
 FROM space_agent_mentions m JOIN space_agent_threads t ON t.id=m.thread_id
 LEFT JOIN space_conversations c ON c.id=t.channel_id AND c.space_id=t.space_id
 LEFT JOIN space_agents a ON a.space_id=t.space_id AND a.agent_id=m.agent_id
 WHERE t.id=$2 AND t.space_id=$3 AND t.channel_id=$4 AND (t.channel_id='general_'||t.space_id OR (c.audience='space' AND c.kind='text'))`, user, thread, space, channel).Scan(&actor, &ch.projectID, &ch.outsider)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	ch.canSend = actor && !ch.outsider && permissions.Has(PermissionMessagesWrite)
	return ch, err
}

func mentionEnvironmentTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, user string, e AgentEnvironment) (AgentEnvironment, error) {
	e.State = "stale"
	if !ch.canSend || config.Getenv("MISTY_AGENT_MENTIONS") != "1" {
		return e, nil
	}
	var anchor, source, audience string
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT a.agent_id,a.revision,a.engine_id,a.engine_model,a.reasoning_effort,a.instructions,
 g.revision,g.audience_digest,m.source_message_id,m.source_digest,to_json(m.selected_ids)
 FROM space_agent_mentions m JOIN space_agent_environments g ON g.thread_id=m.thread_id AND g.agent_id=m.agent_id
 JOIN space_agents a ON a.agent_id=g.agent_id AND a.space_id=$1 AND a.revision=g.agent_revision
 WHERE m.thread_id=$2 AND m.actor_id=$3 AND g.enabled AND g.artifact_id IS NULL AND m.expires_at>now()
 AND a.visibility='public' AND a.engine_id='claude'`, ch.spaceID, e.ThreadID, user).Scan(&e.AgentID, &e.AgentRevision, &e.Engine, &e.model, &e.effort, &e.instructions, &e.Revision, &audience, &anchor, &source, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	var ids []string
	if err = json.Unmarshal(raw, &ids); err != nil {
		return e, err
	}
	text, err := mentionTextTx(ctx, tx, user, ch.spaceID, textChannel(ch.spaceID, ch.conversationID), anchor, e.AgentID, ids)
	if errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceInvalid) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	readers, err := agentThreadReadersTx(ctx, tx, e.ThreadID)
	if err != nil {
		return e, err
	}
	if agentDigest(text) == source && agentDigest(readers) == audience {
		e.State = "enforced"
		e.CanRun = true
	}
	return e, nil
}

// Only visible text goes into model context. URLs behind labels, files, reply
// chains, tool payloads, and the rest of the channel aren't traversed.
func plainMessageTx(ctx context.Context, tx *sql.Tx, space, channel, id, actor, agent string) (string, error) {
	var sender string
	var human bool
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT sender_user_id,agent_author IS NULL,content FROM space_messages
 WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 AND (expires_at IS NULL OR expires_at>now()) FOR SHARE`, id, space, channel).Scan(&sender, &human, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSpaceNotFound
	}
	if err != nil {
		return "", err
	}
	var spans []MessageSpan
	if err = json.Unmarshal(raw, &spans); err != nil {
		return "", err
	}
	if actor != "" && (!human || actor != sender || !mentionsAgent(spans, agent)) {
		return "", ErrSpaceForbidden
	}
	var b strings.Builder
	for _, s := range spans {
		switch s.Type {
		case "text":
			b.WriteString(s.Text)
		case "link":
			if s.Text != "" {
				b.WriteString(s.Text)
			} else {
				b.WriteString(s.Label)
			}
		case "mention":
			if actor != "" && s.AgentID != "" && (s.AgentID != agent || strings.TrimSpace(s.Label) == "") {
				return "", ErrSpaceForbidden
			}
			b.WriteString("@" + s.Label)
		}
	}
	v := strings.TrimSpace(b.String())
	if v == "" {
		return "", ErrSpaceInvalid
	}
	return v, nil
}
func mentionTextTx(ctx context.Context, tx *sql.Tx, user, space, channel, anchor, agent string, ids []string) (string, error) {
	prompt, err := plainMessageTx(ctx, tx, space, channel, anchor, user, agent)
	if err != nil {
		return "", err
	}
	return quotedSelection(prompt, ids, anchor, func(id string) (string, error) { return plainMessageTx(ctx, tx, space, channel, id, "", "") })
}

func quotedSelection(prompt string, ids []string, exclude string, get func(string) (string, error)) (string, error) {
	if len(ids) > 8 {
		return "", ErrSpaceInvalid
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(prompt))
	seen := map[string]bool{exclude: true}
	for i, id := range ids {
		if id == "" || seen[id] {
			return "", ErrSpaceInvalid
		}
		seen[id] = true
		s, err := get(id)
		if err != nil {
			return "", err
		}
		if i == 0 {
			b.WriteString("\n\nSelected messages (quoted for context)")
		}
		b.WriteString("\n\n> " + strings.ReplaceAll(s, "\n", "\n> "))
		if b.Len() > AgentDocumentLimit {
			return "", ErrSpaceInvalid
		}
	}
	if b.Len() == 0 || b.Len() > AgentDocumentLimit {
		return "", ErrSpaceInvalid
	}
	return b.String(), nil
}

func (db *Database) MentionAgent(ctx context.Context, user, space, channel, anchor string, in MentionAgentInput, conns AgentConnections) (MentionAgentRun, error) {
	out := MentionAgentRun{EnvironmentRevision: 1}
	if config.Getenv("MISTY_AGENT_MENTIONS") != "1" {
		return out, ErrSpaceNotFound
	}
	if _, err := cleanAgentNonce(in.ClientNonce); err != nil {
		return out, err
	}
	if in.SelectedIDs == nil {
		in.SelectedIDs = []string{}
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, user, space, channel); err != nil {
			return err
		}
		if _, err := agentAuthorTx(ctx, tx, user, space, in.AgentID); err != nil {
			return err
		}
		prompt, err := mentionTextTx(ctx, tx, user, space, channel, anchor, in.AgentID, in.SelectedIDs)
		if err != nil {
			return err
		}
		if channel == "" {
			channel = "general_" + space
		}
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "mention:"+anchor); err != nil {
			return err
		}
		var same bool
		err = tx.QueryRowContext(ctx, `SELECT thread_id,source_message_id=$1 AND agent_id=$2 AND actor_id=$3 AND client_nonce=$4 AND source_digest=$5 AND selected_ids=$6
 FROM space_agent_mentions WHERE (source_message_id=$1 AND agent_id=$2) OR (actor_id=$3 AND client_nonce=$4)`, anchor, in.AgentID, user, in.ClientNonce, agentDigest(prompt), in.SelectedIDs).Scan(&out.ThreadID, &same)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out.ThreadID = "agent_mention_" + uuid.NewString()
			if _, err = tx.ExecContext(ctx, `INSERT INTO space_agent_threads(id,space_id,channel_id,maker_user_id,main,open) VALUES($1,$2,$3,$4,false,true)`, out.ThreadID, space, channel, user); err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO space_agent_mentions(thread_id,source_message_id,agent_id,actor_id,client_nonce,selected_ids,source_digest) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, out.ThreadID, anchor, in.AgentID, user, in.ClientNonce, in.SelectedIDs, agentDigest(prompt))
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrSpaceConflict
			}
			readers, err := agentThreadReadersTx(ctx, tx, out.ThreadID)
			if err != nil {
				return err
			}
			res, err = tx.ExecContext(ctx, `INSERT INTO space_agent_environments(thread_id,agent_id,agent_revision,revision,enabled,audience_digest,reviewed_by)
 SELECT $1,agent_id,revision,1,true,$2,$3 FROM space_agents
 WHERE space_id=$4 AND agent_id=$5 AND owner_user_id=$3 AND engine_id IN ('claude','codex','gemini','grok','agy')`, out.ThreadID, agentDigest(readers), user, space, in.AgentID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrSpaceForbidden
			}
		case err != nil:
			return err
		case !same:
			return ErrSpaceConflict
		default:
			// An already withdrawn request cannot be revived by replaying its nonce.
			if out.Message, err = db.agentMessageByNonceTx(ctx, tx, out.ThreadID, user, in.ClientNonce); err != nil || out.Message != nil {
				return err
			}
			if out.Queued, err = db.agentQueueEntryByNonceTx(ctx, tx, out.ThreadID, user, in.ClientNonce); err != nil || out.Queued != nil {
				return err
			}
			return ErrSpaceConflict
		}
		body, _ := json.Marshal(map[string]any{"v": 1, "text": prompt})
		send := AgentSend{mention: true, Target: in.TargetDeviceID, HostOnly: true, EnvironmentRevision: 1, ClientNonce: in.ClientNonce, Body: body}
		return db.sendAgentThreadMessageTx(ctx, tx, user, space, channel, out.ThreadID, send, conns, &out.AgentSent)
	})
	return out, err
}

func completedAgentText(raw json.RawMessage) string {
	var body struct {
		Done    bool
		Message struct{ State, Content string }
	}
	if json.Unmarshal(raw, &body) != nil || !body.Done || body.Message.State != "completed" {
		return ""
	}
	return strings.TrimSpace(body.Message.Content)
}
func publishMentionReplyTx(ctx context.Context, tx *sql.Tx, ch *agentChannel, user, thread string, body json.RawMessage) error {
	text := completedAgentText(body)
	if text == "" {
		return ErrSpaceInvalid
	}
	if r := []rune(text); len(r) > MaxAgentReplyChars {
		text = string(r[:MaxAgentReplyChars-1]) + "…"
	}
	e, err := agentEnvironmentTx(ctx, tx, ch, user, thread)
	if err != nil {
		return err
	}
	if !e.CanRun {
		return ErrAgentRequestStale
	}
	var anchor string
	if err = tx.QueryRowContext(ctx, `SELECT source_message_id FROM space_agent_mentions WHERE thread_id=$1 AND actor_id=$2`, thread, user).Scan(&anchor); err != nil {
		return err
	}
	_, err = persistAgentReplyTx(ctx, tx, user, ch.spaceID, textChannel(ch.spaceID, ch.conversationID), AgentReplyInput{AgentID: e.AgentID, ReplyToMessageID: anchor, Model: e.model, Content: []MessageSpan{{Type: "text", Text: text}}})
	return err
}
