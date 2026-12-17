// T3 Code ThreadWorkspaceService.promote (3230a8a3, MIT © 2026 T3 Tools Inc.).
// A managed folder belongs to one thread here. Its contents and path are
// local. Only project metadata and the existing thread identity are linked.
package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"
)

type ThreadProjectInput struct {
	AgentID        string `json:"agent_id"`
	Name           string `json:"name"`
	LastSeq        *int64 `json:"last_seq"`
	SessionVersion *int64 `json:"session_version"`
}

func (db *Database) PromoteThread(ctx context.Context, user, space, conversation, thread, session, device string, in ThreadProjectInput) (*SpaceProject, error) {
	name, err := normalizeProjectName(in.Name)
	if err != nil || name != in.Name || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}) ||
		in.AgentID == "" || in.LastSeq == nil || in.SessionVersion == nil || *in.LastSeq < 0 || *in.SessionVersion < 0 {
		return nil, ErrSpaceInvalid
	}
	if user == "" || session == "" || device == "" || personalChannel(conversation) || mentionThread(thread) {
		return nil, ErrSpaceForbidden
	}
	var out *SpaceProject
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		// The thread lock is shared with sends, queue changes and session updates.
		channel, current, err := agentThreadAccessTx(ctx, tx, user, space, conversation, thread, true)
		if err != nil {
			return err
		}
		if !channel.canSend || channel.projectID != "" || current.makerID != user || current.imported {
			return ErrSpaceForbidden
		}
		var allowed bool
		err = tx.QueryRowContext(ctx, `SELECT true FROM spaces s
          JOIN space_conversations c ON c.space_id=s.id
          JOIN space_agents a ON a.agent_id=c.agent_id AND a.space_id=c.space_id
          WHERE s.id=$1 AND s.lifecycle_state='active' AND s.is_personal AND s.owner_user_id=$2
            AND c.id=$3 AND c.kind='agent' AND c.audience='single' AND c.created_by_user_id=$2 AND c.archived_at IS NULL
            AND a.agent_id=$4 AND a.owner_user_id=$2 AND a.project_id IS NULL
            AND EXISTS(SELECT FROM sessions u JOIN account_devices d ON d.device_id=u.device_id AND d.user_id=u.user_id
              WHERE u.user_id=$2 AND u.token_hash=$5 AND u.device_id=$6 AND u.expires_at>clock_timestamp()
              AND u.client=$7 AND d.platform IN ('macos','windows','linux'))
            FOR SHARE OF s,c,a`, space, user, conversation, in.AgentID, session, device, SessionClientDesktop).Scan(&allowed)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceForbidden
		}
		if err != nil {
			return err
		}
		readers, err := agentThreadReadersTx(ctx, tx, thread)
		if err != nil {
			return err
		}
		if !allowed || len(readers) != 1 || readers[0] != user {
			return ErrSpaceForbidden
		}
		row, err := loadAgentThreadTx(ctx, tx, user, thread)
		if err != nil {
			return err
		}
		if row.EnvironmentRevision != 0 {
			return ErrSpaceForbidden
		}
		if row.LeaseUserID != nil || row.RunMessageID != nil || row.ActiveTurnID != nil || row.Queued != 0 {
			return ErrAgentThreadBusy
		}
		if row.LastSeq != *in.LastSeq || row.SessionVersion != *in.SessionVersion {
			return ErrAgentRequestStale
		}
		var archived bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_thread_reads WHERE thread_id=$1 AND user_id=$2 AND archived_at IS NOT NULL)`, thread, user).Scan(&archived); err != nil {
			return err
		}
		if archived {
			return ErrSpaceForbidden
		}
		if row.PromotedProjectID != nil {
			access, err := memberAccessTx(ctx, tx, space, user)
			if err != nil {
				return err
			}
			out, err = spaceProjectTx(ctx, tx, access, user, space, *row.PromotedProjectID)
			if err != nil {
				return err
			}
			if out.OwnerUserID != user || out.ArchivedAt != nil || out.Name != name {
				return ErrAgentRequestStale
			}
			return nil
		}
		out, err = createProjectTx(ctx, tx, user, space, name, "", "", "", "")
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE space_agent_threads SET promoted_project_id=$2 WHERE id=$1`, thread, out.ID); err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, user, "agent_thread.updated", thread, nil)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type ThreadGroupItem struct {
	ConversationID string `json:"conversation_id"`
	ThreadID       string `json:"thread_id"`
	AgentID        string `json:"agent_id"`
	LastSeq        *int64 `json:"last_seq"`
	SessionVersion *int64 `json:"session_version"`
}

type ThreadGroupProjectInput struct {
	Name    string            `json:"name"`
	Threads []ThreadGroupItem `json:"threads"`
}

func (db *Database) PromoteThreads(ctx context.Context, user, space, session, device string, in ThreadGroupProjectInput) (*SpaceProject, error) {
	name, err := normalizeProjectName(in.Name)
	if err != nil || name != in.Name || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}) || len(in.Threads) == 0 || len(in.Threads) > 20 {
		return nil, ErrSpaceInvalid
	}
	if user == "" || session == "" || device == "" {
		return nil, ErrSpaceForbidden
	}
	items := slices.Clone(in.Threads)
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.ConversationID == "" || item.ThreadID == "" || item.AgentID == "" ||
			item.LastSeq == nil || item.SessionVersion == nil || *item.LastSeq < 0 || *item.SessionVersion < 0 ||
			seen[item.ThreadID] {
			return nil, ErrSpaceInvalid
		}
		if personalChannel(item.ConversationID) || mentionThread(item.ThreadID) {
			return nil, ErrSpaceForbidden
		}
		seen[item.ThreadID] = true
	}
	slices.SortFunc(items, func(a, b ThreadGroupItem) int {
		return strings.Compare(a.ThreadID, b.ThreadID)
	})

	var out *SpaceProject
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		type checked struct {
			item    ThreadGroupItem
			channel *agentChannel
			row     AgentThread
		}
		batch := make([]checked, 0, len(items))
		var existingProjectID string
		var anyPromoted, anyUnpromoted bool

		for _, item := range items {
			channel, current, err := agentThreadAccessTx(ctx, tx, user, space, item.ConversationID, item.ThreadID, true)
			if err != nil {
				return err
			}
			if !channel.canSend || channel.projectID != "" || current.makerID != user || current.imported {
				return ErrSpaceForbidden
			}
			var allowed bool
			err = tx.QueryRowContext(ctx, `SELECT true FROM spaces s
              JOIN space_conversations c ON c.space_id=s.id
              JOIN space_agents a ON a.agent_id=c.agent_id AND a.space_id=c.space_id
              WHERE s.id=$1 AND s.lifecycle_state='active' AND s.is_personal AND s.owner_user_id=$2
                AND c.id=$3 AND c.kind='agent' AND c.audience='single' AND c.created_by_user_id=$2 AND c.archived_at IS NULL
                AND a.agent_id=$4 AND a.owner_user_id=$2 AND a.project_id IS NULL
                AND EXISTS(SELECT FROM sessions u JOIN account_devices d ON d.device_id=u.device_id AND d.user_id=u.user_id
                  WHERE u.user_id=$2 AND u.token_hash=$5 AND u.device_id=$6 AND u.expires_at>clock_timestamp()
                  AND u.client=$7 AND d.platform IN ('macos','windows','linux'))
                FOR SHARE OF s,c,a`, space, user, item.ConversationID, item.AgentID, session, device, SessionClientDesktop).Scan(&allowed)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceForbidden
			}
			if err != nil {
				return err
			}
			readers, err := agentThreadReadersTx(ctx, tx, item.ThreadID)
			if err != nil {
				return err
			}
			if !allowed || len(readers) != 1 || readers[0] != user {
				return ErrSpaceForbidden
			}
			row, err := loadAgentThreadTx(ctx, tx, user, item.ThreadID)
			if err != nil {
				return err
			}
			if row.EnvironmentRevision != 0 {
				return ErrSpaceForbidden
			}
			if row.LeaseUserID != nil || row.RunMessageID != nil || row.ActiveTurnID != nil || row.Queued != 0 {
				return ErrAgentThreadBusy
			}
			if row.LastSeq != *item.LastSeq || row.SessionVersion != *item.SessionVersion {
				return ErrAgentRequestStale
			}
			var archived bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_thread_reads WHERE thread_id=$1 AND user_id=$2 AND archived_at IS NOT NULL)`, item.ThreadID, user).Scan(&archived); err != nil {
				return err
			}
			if archived {
				return ErrSpaceForbidden
			}
			if row.PromotedProjectID != nil {
				anyPromoted = true
				if existingProjectID == "" {
					existingProjectID = *row.PromotedProjectID
				} else if existingProjectID != *row.PromotedProjectID {
					return ErrAgentRequestStale
				}
			} else {
				anyUnpromoted = true
			}
			batch = append(batch, checked{item: item, channel: channel, row: row})
		}

		if anyPromoted {
			if anyUnpromoted {
				return ErrAgentRequestStale
			}
			access, err := memberAccessTx(ctx, tx, space, user)
			if err != nil {
				return err
			}
			out, err = spaceProjectTx(ctx, tx, access, user, space, existingProjectID)
			if err != nil {
				return err
			}
			if out.OwnerUserID != user || out.ArchivedAt != nil || out.Name != name {
				return ErrAgentRequestStale
			}
			return nil
		}

		out, err = createProjectTx(ctx, tx, user, space, name, "", "", "", "")
		if err != nil {
			return err
		}
		for _, entry := range batch {
			if _, err = tx.ExecContext(ctx, `UPDATE space_agent_threads SET promoted_project_id=$2 WHERE id=$1`, entry.item.ThreadID, out.ID); err != nil {
				return err
			}
			if err = recordAgentThreadEventTx(ctx, tx, entry.channel, user, "agent_thread.updated", entry.item.ThreadID, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
