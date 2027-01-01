package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/spaces"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

func deriveThreadName(spans []MessageSpan) string {
	var b strings.Builder
	for _, s := range spans {
		if s.Type == "text" {
			b.WriteString(s.Text)
		} else if s.Label != "" {
			b.WriteString(s.Label)
		}
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	if clean == "" {
		return "Thread"
	}
	runes := []rune(clean)
	if len(runes) > 80 {
		return strings.TrimSpace(string(runes[:80]))
	}
	return clean
}

func normalizeThreadName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return "", ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return "", ErrContentNotAllowed
	}
	return name, nil
}

// ensureThreadRecordTx creates a space_threads record for rootID if one does not yet exist,
// and bumps last_reply_at on reply. Refuses replies if the thread is closed or locked.
func ensureThreadRecordTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, rootID string) error {
	var state string
	var isPrivate bool
	err := tx.QueryRowContext(ctx, `SELECT state,is_private FROM space_threads WHERE root_message_id=$1 FOR UPDATE`, rootID).Scan(&state, &isPrivate)
	if errors.Is(err, sql.ErrNoRows) {
		var raw []byte
		var rootSender string
		if err := tx.QueryRowContext(ctx, `SELECT content,sender_user_id FROM space_messages WHERE id=$1 AND space_id=$2`, rootID, spaceID).Scan(&raw, &rootSender); err != nil {
			return err
		}
		var spans []MessageSpan
		_ = json.Unmarshal(raw, &spans)
		name := deriveThreadName(spans)
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_threads(root_message_id,space_id,conversation_id,name,state,is_private,created_by_user_id,last_reply_at)
			VALUES($1,$2,NULLIF($3,''),$4,'open',FALSE,$5,NOW()) ON CONFLICT(root_message_id) DO NOTHING`,
			rootID, spaceID, conversationID, name, rootSender); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if isPrivate {
		if err := requirePrivateThreadMemberTx(ctx, tx, userID, rootID); err != nil {
			return err
		}
	}
	if state == "locked" {
		return ErrSpaceForbidden
	}
	if state == "closed" {
		// Automatically reopen a closed (non-locked) thread only if the user can manage threads or reopen; otherwise refuse until explicitly reopened.
		return ErrSpaceForbidden
	}
	_, err = tx.ExecContext(ctx, `UPDATE space_threads SET last_reply_at=NOW(),updated_at=NOW() WHERE root_message_id=$1`, rootID)
	return err
}

// threadIsPrivateTx holds for a private thread. A message nobody made a thread of is as open as its channel.
func threadIsPrivateTx(ctx context.Context, tx *sql.Tx, rootID string) (bool, error) {
	var private bool
	err := tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootID).Scan(&private)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return private, err
}

// requirePrivateThreadMemberTx lets in only the people in the thread, like a direct message. Owning the Space opens
// neither. Search says the same in privateThreadVisibleSQL.
func requirePrivateThreadMemberTx(ctx context.Context, tx *sql.Tx, userID, rootID string) error {
	var isMember bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_thread_members WHERE root_message_id=$1 AND user_id=$2)`, rootID, userID).Scan(&isMember); err != nil {
		return err
	}
	if !isMember {
		return ErrSpaceNotFound
	}
	return nil
}

func canViewThreadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, rootID string) error {
	if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
		return err
	}
	private, err := threadIsPrivateTx(ctx, tx, rootID)
	if err != nil || !private {
		return err
	}
	return requirePrivateThreadMemberTx(ctx, tx, userID, rootID)
}

type ThreadUpdateInput struct {
	Name           *string
	State          *string
	AutoCloseHours *int
}

func (db *Database) StartNamedThread(ctx context.Context, userID, spaceID, conversationID, rootID, name string, isPrivate bool, memberUserIDs []string, initialContent []MessageSpan, tagIDs []string, attachmentIDs []string) (*SpaceThread, error) {
	cleanName, err := normalizeThreadName(name)
	if err != nil {
		return nil, err
	}
	attachmentIDs = uniqueSpaceIDs(attachmentIDs)
	var out *SpaceThread
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionThreadsCreate); err != nil {
			return err
		}
		if isPrivate {
			if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, spaces.PermissionThreadsPrivate); err != nil {
				return err
			}
		}
		var validTags []string
		if conversationID != "" {
			validTags, err = validateForumTagIDsTx(ctx, tx, userID, spaceID, conversationID, tagIDs)
			if err != nil {
				return err
			}
		}
		// If no rootID was provided (e.g. starting a standalone private thread or forum post), create a root message first.
		if rootID == "" {
			if len(initialContent) == 0 && len(attachmentIDs) == 0 {
				initialContent = []MessageSpan{{Type: "text", Text: cleanName}}
			}
			if err := validateMessageWithReferences(initialContent, len(attachmentIDs)); err != nil {
				return err
			}
			rootID = "msg_" + uuid.NewString()
			raw, _ := json.Marshal(initialContent)
			var rootSeq int64
			if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,content,artifact_ids)
				VALUES($1,$2,NULLIF($3,''),$4,$5,'{}') RETURNING seq`,
				rootID, spaceID, conversationID, userID, raw).Scan(&rootSeq); err != nil {
				return err
			}
			for _, attID := range attachmentIDs {
				var ok bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_message_attachments a JOIN space_library_uploads u ON u.id=a.upload_id
					WHERE a.id=$1 AND a.space_id=$2 AND a.uploader_user_id=$3 AND a.message_id IS NULL AND a.task_id IS NULL AND a.lifecycle_state='ready'
					  AND (u.conversation_id IS NULL OR u.conversation_id=NULLIF($4,'')))`, attID, spaceID, userID, conversationID).Scan(&ok); err != nil || !ok {
					return ErrSpaceInvalid
				}
				if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET message_id=$1 WHERE id=$2`, rootID, attID); err != nil {
					return err
				}
			}
		} else {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 AND thread_root_id IS NULL)`,
				rootID, spaceID, conversationID).Scan(&exists); err != nil || !exists {
				return ErrSpaceNotFound
			}
			if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_threads(root_message_id,space_id,conversation_id,name,state,is_private,created_by_user_id,last_reply_at)
			VALUES($1,$2,NULLIF($3,''),$4,'open',$5,$6,NOW())
			ON CONFLICT(root_message_id) DO UPDATE SET name=excluded.name,updated_at=NOW()`,
			rootID, spaceID, conversationID, cleanName, isPrivate, userID); err != nil {
			return err
		}
		for _, tagID := range validTags {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_thread_tags(root_message_id,tag_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, rootID, tagID); err != nil {
				return err
			}
		}
		members := uniqueSpaceIDs(append([]string{userID}, memberUserIDs...))
		for _, memberID := range members {
			var inSpace bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, memberID).Scan(&inSpace); err != nil || !inSpace {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_thread_members(root_message_id,user_id,added_by_user_id)
				VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, rootID, memberID, userID); err != nil {
				return err
			}
			if err := followThreadTx(ctx, tx, memberID, rootID, 0); err != nil {
				return err
			}
		}
		if !isPrivate {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "thread.updated", rootID, map[string]any{
				"conversation_id": conversationID,
				"thread_root_id":  rootID,
				"name":            cleanName,
				"state":           "open",
			}); err != nil {
				return err
			}
			var convKind string
			if conversationID != "" {
				_ = tx.QueryRowContext(ctx, `SELECT kind FROM space_conversations WHERE id=$1`, conversationID).Scan(&convKind)
			}
			if convKind != ChannelKindForum {
				_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "thread_started", usernameForSystemTx(ctx, tx, userID)+" started a thread: "+cleanName)
			}
		} else {
			for _, memberID := range members {
				if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "thread.updated", rootID, map[string]any{
					"conversation_id": conversationID,
					"thread_root_id":  rootID,
					"name":            cleanName,
					"state":           "open",
					"is_private":      true,
					"viewer_user_id":  memberID,
				}); err != nil {
					return err
				}
			}
		}
		loaded, err := loadSingleThreadTx(ctx, tx, userID, spaceID, rootID)
		if err != nil {
			return err
		}
		out = loaded
		tmp := []SpaceThread{*out}
		if err := loadThreadTagsTx(ctx, tx, tmp); err != nil {
			return err
		}
		out.TagIDs = tmp[0].TagIDs
		return nil
	})
	return out, err
}

func (db *Database) UpdateSpaceThread(ctx context.Context, userID, spaceID, rootID string, patch ThreadUpdateInput) (*SpaceThread, error) {
	if patch.Name == nil && patch.State == nil && patch.AutoCloseHours == nil {
		return nil, ErrSpaceInvalid
	}
	var cleanName string
	if patch.Name != nil {
		var err error
		cleanName, err = normalizeThreadName(*patch.Name)
		if err != nil {
			return nil, err
		}
	}
	if patch.State != nil {
		switch *patch.State {
		case "open", "closed", "locked":
		default:
			return nil, ErrSpaceInvalid
		}
	}
	if patch.AutoCloseHours != nil && (*patch.AutoCloseHours < 0 || *patch.AutoCloseHours > 8760) {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceThread
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		// Ensure record exists for legacy threads.
		var curName, curState, creatorID string
		var curAutoClose int
		err = tx.QueryRowContext(ctx, `SELECT name,state,COALESCE(created_by_user_id,''),auto_close_hours FROM space_threads WHERE root_message_id=$1 FOR UPDATE`, rootID).
			Scan(&curName, &curState, &creatorID, &curAutoClose)
		if errors.Is(err, sql.ErrNoRows) {
			var raw []byte
			if err := tx.QueryRowContext(ctx, `SELECT content,sender_user_id FROM space_messages WHERE id=$1`, rootID).Scan(&raw, &creatorID); err != nil {
				return err
			}
			var spans []MessageSpan
			_ = json.Unmarshal(raw, &spans)
			curName, curState, curAutoClose = deriveThreadName(spans), "open", 168
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_threads(root_message_id,space_id,conversation_id,name,state,is_private,created_by_user_id,last_reply_at)
				VALUES($1,$2,NULLIF($3,''),$4,'open',FALSE,$5,NOW())`, rootID, spaceID, conversationID, curName, creatorID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		perms, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		canManage := perms.Has(spaces.PermissionThreadsManage) || perms.Has(PermissionMessagesManage) || perms.Has(PermissionAdministrator)
		if patch.State != nil && *patch.State == "locked" && !canManage {
			return ErrSpaceForbidden
		}
		if curState == "locked" && !canManage {
			return ErrSpaceForbidden
		}
		if userID != creatorID && !canManage {
			return ErrSpaceForbidden
		}
		nextName := curName
		if patch.Name != nil {
			nextName = cleanName
		}
		nextState := curState
		if patch.State != nil {
			nextState = *patch.State
		}
		nextAutoClose := curAutoClose
		if patch.AutoCloseHours != nil {
			nextAutoClose = *patch.AutoCloseHours
		}
		var closedBy sql.NullString
		var closedAt sql.NullTime
		if nextState == "closed" || nextState == "locked" {
			closedBy = sql.NullString{String: userID, Valid: true}
			closedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_threads
			SET name=$1,state=$2,auto_close_hours=$3,closed_by_user_id=$4,closed_at=$5,updated_at=NOW()
			WHERE root_message_id=$6`, nextName, nextState, nextAutoClose, closedBy, closedAt, rootID); err != nil {
			return err
		}
		if err := recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootID, "thread.updated", rootID, map[string]any{
			"conversation_id": conversationID,
			"thread_root_id":  rootID,
			"name":            nextName,
			"state":           nextState,
		}); err != nil {
			return err
		}
		out, err = loadSingleThreadTx(ctx, tx, userID, spaceID, rootID)
		return err
	})
	return out, err
}
