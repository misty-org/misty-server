package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxAgentReplyChars     = 16000
	maxAgentReplySteps     = 200
	maxAgentReplyStepRunes = 300
	maxAgentReplyModel     = 200
	maxAgentReplyChain     = 4
)

type AgentReplyInput struct {
	AgentID          string        `json:"agent_id"`
	ReplyToMessageID string        `json:"reply_to_message_id"`
	Content          []MessageSpan `json:"content"`
	Steps            []string      `json:"steps"`
	Model            string        `json:"model"`
	ClientNonce      string        `json:"client_nonce"`
}

func markAgentSender(out *SpaceMessage) {
	ownerName := out.SenderName
	out.SenderKind = "agent"
	if out.Agent != nil {
		out.SenderAgentID = out.Agent.AgentID
		out.SenderName = out.Agent.Name
		out.Sender = SpaceMessageSender{
			Kind:        "agent",
			AgentID:     out.Agent.AgentID,
			RunByUserID: out.SenderUserID,
			RunByName:   ownerName,
			DisplayName: out.Agent.Name,
		}
		return
	}
	out.Sender = SpaceMessageSender{
		Kind:        "agent",
		AgentID:     out.SenderAgentID,
		RunByUserID: out.SenderUserID,
		RunByName:   ownerName,
		DisplayName: out.SenderName,
	}
}

func validAgentReplyContent(content []MessageSpan) bool {
	if len(content) == 0 {
		return false
	}
	chars := 0
	for _, span := range content {
		switch span.Type {
		case "text", "mention", "link":
		default:
			return false
		}
		chars += utf8.RuneCountInString(span.Text) + utf8.RuneCountInString(span.Label)
	}
	return chars > 0 && chars <= MaxAgentReplyChars
}

func mentionsAgent(content []MessageSpan, agentID string) bool {
	for _, span := range content {
		if span.Type == "mention" && span.AgentID == agentID {
			return true
		}
	}
	return false
}

func requireAgentMentionTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) error {
	visible, err := agentVisibleTx(ctx, tx, userID, spaceID, agentID)
	if err != nil {
		return err
	}
	if !visible {
		return ErrSpaceInvalid
	}
	return nil
}

func requireAgentOwnerTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(owner_user_id,'') FROM space_agents WHERE space_id=$1 AND agent_id=$2`,
		spaceID, agentID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSpaceInvalid
	}
	if err != nil {
		return err
	}
	if owner == "" || owner != userID {
		return ErrSpaceForbidden
	}
	return nil
}

func agentAuthorTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) (*MessageAgentAuthor, error) {
	if err := requireAgentOwnerTx(ctx, tx, userID, spaceID, agentID); err != nil {
		return nil, err
	}
	if err := requireAgentMentionTx(ctx, tx, userID, spaceID, agentID); err != nil {
		return nil, err
	}
	if outsider, err := agentProjectOutsiderTx(ctx, tx, userID, spaceID, agentID); err != nil {
		return nil, err
	} else if outsider {
		return nil, ErrAgentProjectMember
	}
	author := &MessageAgentAuthor{AgentID: agentID, Steps: []string{}}
	var avatar []byte
	err := tx.QueryRowContext(ctx, `SELECT agent_name,icon,avatar FROM space_agents WHERE space_id=$1 AND agent_id=$2 AND owner_user_id=$3`,
		spaceID, agentID, userID).Scan(&author.Name, &author.Icon, &avatar)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceInvalid
	}
	if err != nil {
		return nil, err
	}
	author.Avatar = json.RawMessage(avatar)
	return author, nil
}

func agentReplyChainTx(ctx context.Context, tx *sql.Tx, messageID string) (int, error) {
	depth := 0
	for messageID != "" && depth <= maxAgentReplyChain {
		var agent bool
		var parent string
		err := tx.QueryRowContext(ctx, `SELECT agent_author IS NOT NULL,COALESCE(reply_to_message_id,'') FROM space_messages WHERE id=$1`, messageID).Scan(&agent, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, err
		}
		if !agent {
			break
		}
		depth++
		messageID = parent
	}
	return depth, nil
}

func (db *Database) CreateAgentReply(ctx context.Context, userID, spaceID, conversationID string, input AgentReplyInput) (*SpaceMessage, error) {
	if config.Getenv("MISTY_AGENT_MENTIONS") == "1" {
		return nil, ErrSpaceForbidden
	}
	var out *SpaceMessage
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = persistAgentReplyTx(ctx, tx, userID, spaceID, conversationID, input)
		return err
	})
	return out, err
}

func persistAgentReplyTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string, input AgentReplyInput) (*SpaceMessage, error) {
	input.AgentID = strings.TrimSpace(input.AgentID)
	input.ReplyToMessageID = strings.TrimSpace(input.ReplyToMessageID)
	input.ClientNonce = strings.TrimSpace(input.ClientNonce)
	input.Model = strings.TrimSpace(input.Model)
	if input.AgentID == "" || input.ReplyToMessageID == "" || len(input.ClientNonce) > 128 ||
		!validAgentReplyContent(input.Content) || len(input.Steps) > maxAgentReplySteps || !runesAtMost(input.Model, maxAgentReplyModel) {
		return nil, ErrSpaceInvalid
	}
	steps := make([]string, 0, len(input.Steps))
	for _, step := range input.Steps {
		step = strings.TrimSpace(step)
		if step == "" {
			continue
		}
		if !runesAtMost(step, maxAgentReplyStepRunes) {
			return nil, ErrSpaceInvalid
		}
		steps = append(steps, step)
	}
	out := &SpaceMessage{ID: "msg_" + uuid.NewString(), ClientNonce: input.ClientNonce, SpaceID: spaceID, ConversationID: conversationID, SenderUserID: userID,
		Content: input.Content, ArtifactIDs: []string{}, Artifacts: []MessageArtifact{}, Attachments: []MessageAttachment{}, Reactions: []SpaceMessageReaction{},
		ReplyToMessageID: input.ReplyToMessageID}
	err := func() error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if input.ClientNonce != "" {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:message-nonce:"+userID+":"+input.ClientNonce); err != nil {
				return err
			}
			existing, err := spaceMessageByClientNonceTx(ctx, tx, userID, input.ClientNonce)
			if err != nil {
				return err
			}
			if existing != nil {
				if existing.SpaceID != spaceID || existing.ConversationID != conversationID || existing.Agent == nil {
					return ErrSpaceInvalid
				}
				out = existing
				return nil
			}
		}
		var askedBy, threadRootID string
		var askedRaw []byte
		err := tx.QueryRowContext(ctx, `SELECT sender_user_id,content,COALESCE(thread_root_id,'') FROM space_messages
			WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3`, input.ReplyToMessageID, spaceID, conversationID).Scan(&askedBy, &askedRaw, &threadRootID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInvalid
		}
		if err != nil {
			return err
		}
		var asked []MessageSpan
		if err := json.Unmarshal(askedRaw, &asked); err != nil {
			return err
		}
		if askedBy != userID || !mentionsAgent(asked, input.AgentID) {
			return ErrSpaceForbidden
		}
		if depth, err := agentReplyChainTx(ctx, tx, input.ReplyToMessageID); err != nil {
			return err
		} else if depth >= maxAgentReplyChain {
			return ErrSpaceConflict
		}
		author, err := agentAuthorTx(ctx, tx, userID, spaceID, input.AgentID)
		if err != nil {
			return err
		}
		author.Steps = steps
		author.Model = input.Model
		out.Agent = author
		out.ThreadRootID = threadRootID
		for _, span := range input.Content {
			if span.AgentID != "" {
				if err := requireAgentMentionTx(ctx, tx, userID, spaceID, span.AgentID); err != nil {
					return err
				}
			}
			if span.UserID != "" || span.RoleID != "" {
				return ErrSpaceInvalid
			}
		}
		raw, _ := json.Marshal(input.Content)
		authorRaw, _ := json.Marshal(author)
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,sender_kind,sender_agent_id,content,artifact_ids,reply_to_message_id,thread_root_id,expires_at,client_nonce,agent_author)
			VALUES($1,$2,NULLIF($3,''),$4,'agent',$5,$6,'{}',$7,NULLIF($8,''),NULL,NULLIF($9,''),$10) RETURNING seq,created_at`,
			out.ID, spaceID, conversationID, userID, author.AgentID, raw, input.ReplyToMessageID, threadRootID, input.ClientNonce, authorRaw).Scan(&out.Seq, &out.CreatedAt); err != nil {
			return err
		}
		if conversationID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET updated_at=NOW() WHERE id=$1`, conversationID); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT username,avatar_version,avatar_decoration FROM users WHERE id=$1`, userID).Scan(&out.SenderName, &out.SenderAvatarVersion, &out.SenderAvatarDecoration); err != nil {
			return err
		}
		markAgentSender(out)
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", out.ID, out)
		return err
	}()
	if err != nil {
		return nil, err
	}
	return out, nil
}
