package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// ListSharedBuildChats lists Build chats currently shared read-only with viewerUserID (optionally filtered by spaceID).
func (db *Database) ListSharedBuildChats(ctx context.Context, viewerUserID, spaceID string) ([]SharedBuildChatSummary, error) {
	spaceID = strings.TrimSpace(spaceID)
	out := []SharedBuildChatSummary{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var item SharedBuildChatSummary
			if err := rows.Scan(
				&item.SessionID,
				&item.SpaceID,
				&item.SpaceName,
				&item.OwnerUserID,
				&item.OwnerName,
				&item.OwnerAvatarVersion,
				&item.Title,
				&item.EngineID,
				&item.Status,
				&item.UpdatedAt,
				&item.SharedAt,
				&item.Level,
				&item.InMachine,
				&item.HandedAt,
			); err != nil {
				return err
			}
			out = append(out, item)
			return nil
		}, `
			SELECT c.session_id,
			       c.space_id,
			       s.name,
			       c.owner_user_id,
			       owner_u.username,
			       owner_u.avatar_version,
			       COALESCE(NULLIF(oas.title, ''), NULLIF(c.title, ''), 'Build chat'),
			       COALESCE(NULLIF(oas.engine_id, ''), c.engine_id),
			       oas.status,
			       GREATEST(oas.updated_at, c.updated_at),
			       v.created_at,
			       v.level,
			       c.in_machine,
			       v.handed_at
			FROM shared_build_chat_viewers v
			JOIN shared_build_chats c ON c.session_id = v.session_id
			JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
			JOIN space_members sm_viewer ON sm_viewer.space_id = c.space_id AND sm_viewer.user_id = v.user_id
			JOIN space_members sm_owner ON sm_owner.space_id = c.space_id AND sm_owner.user_id = c.owner_user_id
			JOIN owner_agent_sessions oas ON oas.id = c.session_id AND oas.owner_user_id = c.owner_user_id AND oas.archived_at IS NULL
			JOIN users owner_u ON owner_u.id = c.owner_user_id AND owner_u.lifecycle_state = 'active'
			WHERE v.user_id = $1
			  AND ($2 = '' OR c.space_id = $2)
			  AND oas.workspace_id NOT LIKE 'page:%'
			  AND oas.workspace_id NOT LIKE 'bot:%'
			  AND oas.workspace_id NOT LIKE 'helper:%'
			  AND (oas.started_by IS NULL OR oas.started_by IN ('null'::jsonb, '{}'::jsonb))
			  AND NOT EXISTS(SELECT 1 FROM owner_bots b WHERE b.owner_user_id = c.owner_user_id AND b.thread_id = c.session_id)
			  AND NOT EXISTS(SELECT 1 FROM owner_bot_conversations bc WHERE bc.owner_user_id = c.owner_user_id AND bc.id = c.session_id)
			ORDER BY GREATEST(oas.updated_at, c.updated_at) DESC, c.session_id ASC
			LIMIT 200
		`, viewerUserID, spaceID)
	})
	return out, err
}

// ListSharedBuildChatTurns returns strictly sanitized turns of a Build chat shared read-only with viewerUserID.
// Supports either `beforeID` (older page) or `afterChange` (incremental live updates).
func (db *Database) ListSharedBuildChatTurns(
	ctx context.Context,
	viewerUserID, sessionID, beforeID string,
	afterChange *int64,
) (*SharedBuildChatTurnPage, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(sessionID) > 128 {
		return nil, ErrSharedBuildChatInvalid
	}
	if afterChange != nil && *afterChange < 0 {
		return nil, ErrSharedBuildChatInvalid
	}

	page := &SharedBuildChatTurnPage{Turns: []SharedBuildChatTurn{}}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `
			SELECT c.session_id,
			       c.space_id,
			       s.name,
			       c.owner_user_id,
			       owner_u.username,
			       owner_u.avatar_version,
			       COALESCE(NULLIF(oas.title, ''), NULLIF(c.title, ''), 'Build chat'),
			       COALESCE(NULLIF(oas.engine_id, ''), c.engine_id),
			       oas.status,
			       GREATEST(oas.updated_at, c.updated_at),
			       v.created_at,
			       v.level,
			       c.in_machine,
			       v.handed_at
			FROM shared_build_chat_viewers v
			JOIN shared_build_chats c ON c.session_id = v.session_id
			JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
			JOIN space_members sm_viewer ON sm_viewer.space_id = c.space_id AND sm_viewer.user_id = v.user_id
			JOIN space_members sm_owner ON sm_owner.space_id = c.space_id AND sm_owner.user_id = c.owner_user_id
			JOIN owner_agent_sessions oas ON oas.id = c.session_id AND oas.owner_user_id = c.owner_user_id AND oas.archived_at IS NULL
			JOIN users owner_u ON owner_u.id = c.owner_user_id AND owner_u.lifecycle_state = 'active'
			WHERE v.session_id = $1 AND v.user_id = $2
		`, sessionID, viewerUserID).Scan(
			&page.Chat.SessionID,
			&page.Chat.SpaceID,
			&page.Chat.SpaceName,
			&page.Chat.OwnerUserID,
			&page.Chat.OwnerName,
			&page.Chat.OwnerAvatarVersion,
			&page.Chat.Title,
			&page.Chat.EngineID,
			&page.Chat.Status,
			&page.Chat.UpdatedAt,
			&page.Chat.SharedAt,
			&page.Chat.Level,
			&page.Chat.InMachine,
			&page.Chat.HandedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSharedBuildChatNotFound
		}
		if err != nil {
			return err
		}
		// Defense-in-depth: re-verify the session is still a plain shareable Build chat.
		if _, _, err := checkShareableBuildSessionTx(ctx, tx, page.Chat.OwnerUserID, sessionID); err != nil {
			return ErrSharedBuildChatNotFound
		}

		var rows *sql.Rows
		if afterChange != nil {
			rows, err = tx.QueryContext(ctx, `
				SELECT id, state, document, change, started_at, updated_at
				FROM owner_agent_turns
				WHERE session_id = $1 AND change > $2
				ORDER BY change ASC
				LIMIT $3
			`, sessionID, *afterChange, sharedBuildChatPageSize+1)
		} else {
			rows, err = tx.QueryContext(ctx, `
				SELECT id, state, document, change, started_at, updated_at
				FROM owner_agent_turns
				WHERE session_id = $1 AND ($2 = '' OR (started_at, id) < (
					SELECT started_at, id FROM owner_agent_turns WHERE session_id = $1 AND id = $2))
				ORDER BY started_at DESC, id DESC
				LIMIT $3
			`, sessionID, strings.TrimSpace(beforeID), sharedBuildChatPageSize+1)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t SharedBuildChatTurn
			var rawDoc []byte
			if err := rows.Scan(&t.ID, &t.State, &rawDoc, &t.Change, &t.StartedAt, &t.UpdatedAt); err != nil {
				return err
			}
			t.Document = SanitizeSharedBuildTurnDocument(json.RawMessage(rawDoc))
			page.Turns = append(page.Turns, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(page.Turns) > sharedBuildChatPageSize {
		page.Turns = page.Turns[:sharedBuildChatPageSize]
		page.HasMore = true
	}
	if afterChange == nil {
		slices.Reverse(page.Turns)
	}
	return page, nil
}

func sharedBuildChatTitle(title string) string {
	title = strings.TrimSpace(strings.ReplaceAll(title, "\x00", ""))
	if utf8.RuneCountInString(title) <= 200 {
		return title
	}
	runes := []rune(title)
	return string(runes[:200])
}
