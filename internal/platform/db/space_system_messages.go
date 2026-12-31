package db

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"
)

// insertSystemMessageTx writes a quiet system line (joined, pinned, renamed, thread_started, call_started)
// into a channel's message stream with plain text spans so every client (including phone) displays it cleanly.
func insertSystemMessageTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, actorID, systemKind, text string) (*SpaceMessage, error) {
	if text == "" {
		return nil, nil
	}
	content := []MessageSpan{{Type: "text", Text: text}}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	out := &SpaceMessage{
		ID:             "msg_" + uuid.NewString(),
		SpaceID:        spaceID,
		ConversationID: conversationID,
		SenderUserID:   actorID,
		SenderKind:     "system",
		SystemKind:     systemKind,
		Content:        content,
		Artifacts:      []MessageArtifact{},
		Attachments:    []MessageAttachment{},
		Reactions:      []SpaceMessageReaction{},
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,sender_kind,system_kind,content,artifact_ids)
		VALUES($1,$2,NULLIF($3,''),$4,'system',$5,$6,'{}') RETURNING seq,created_at`,
		out.ID, spaceID, conversationID, actorID, systemKind, raw).Scan(&out.Seq, &out.CreatedAt); err != nil {
		return nil, err
	}
	if actorID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'System'),COALESCE(avatar_version,0) FROM users WHERE id=$1`, actorID).Scan(&out.SenderName, &out.SenderAvatarVersion)
	}
	if out.SenderName == "" {
		out.SenderName = "System"
	}
	out.Sender = SpaceMessageSender{Kind: "system", UserID: actorID, DisplayName: out.SenderName, AvatarVersion: out.SenderAvatarVersion}
	if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "message.created", out.ID, out); err != nil {
		return nil, err
	}
	return out, nil
}

func usernameForSystemTx(ctx context.Context, tx *sql.Tx, userID string) string {
	var name string
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(username,''),'Someone') FROM users WHERE id=$1`, userID).Scan(&name)
	if name == "" {
		return "Someone"
	}
	return name
}
