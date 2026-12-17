package db

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type AgentThreadLifecycle struct {
	ArchivedAt   *time.Time `json:"archived_at"`
	SettledAt    *time.Time `json:"settled_at"`
	SnoozedUntil *time.Time `json:"snoozed_until"`
	GroupName    *string    `json:"group_name"`
}

func (db *Database) SetAgentThreadLifecycle(ctx context.Context, userID, spaceID, conversationID, threadID string, patch AgentThreadLifecyclePatch) (AgentThreadLifecycle, error) {
	var out AgentThreadLifecycle
	guarded := patch.ExpectedLastSeq != nil
	if guarded && !patch.validTriage() {
		return out, ErrSpaceInvalid
	}
	if patch.Archived != nil && (patch.Settled != nil || patch.GroupName != nil || patch.ClearGroup || patch.SnoozedUntil != nil || patch.ClearSnooze) {
		return out, ErrSpaceInvalid
	}
	if patch.GroupName != nil && len(strings.TrimSpace(*patch.GroupName)) > 64 {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		archive := patch.Archived != nil && *patch.Archived
		_, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, archive || guarded)
		if err != nil {
			return err
		}
		if guarded {
			if err := guardAgentItemTx(ctx, tx, userID, thread, *patch.ExpectedLastSeq); err != nil {
				return err
			}
		}
		if patch.Archived != nil {
			// A reader must also be able to recover the thread from this
			// Space's agent index. Personal and mentions have other scopes.
			var shared bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT FROM space_conversations c JOIN spaces s ON s.id=c.space_id
				WHERE c.id=$1 AND c.space_id=$2 AND c.kind='agent'
				AND NOT s.is_personal AND misty_can_read_space_conversation(c.id, $3)
			)`, conversationID, spaceID, userID).Scan(&shared); err != nil {
				return err
			}
			if !shared {
				return ErrSpaceNotFound
			}
		}
		// T3 blocks archiving active threads. Serialize with new work, never end a
		// lease or discard a queued turn. Restoration is always safe.
		if archive {
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_leases WHERE thread_id=$1)
				OR EXISTS(SELECT 1 FROM space_agent_queue WHERE thread_id=$1)`, threadID).Scan(&busy); err != nil {
				return err
			}
			if busy || thread.importing {
				return ErrAgentThreadBusy
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_agent_thread_reads (thread_id, user_id, read_seq)
			VALUES ($1, $2, 0) ON CONFLICT (thread_id, user_id) DO NOTHING`, threadID, userID); err != nil {
			return err
		}
		if patch.Archived != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads
				SET archived_at=CASE WHEN $3 THEN COALESCE(archived_at, now()) ELSE NULL END
				WHERE thread_id=$1 AND user_id=$2`, threadID, userID, archive); err != nil {
				return err
			}
		}
		if patch.Settled != nil {
			if *patch.Settled {
				if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET settled_at=now(), snoozed_until=NULL WHERE thread_id=$1 AND user_id=$2`, threadID, userID); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET settled_at=NULL WHERE thread_id=$1 AND user_id=$2`, threadID, userID); err != nil {
					return err
				}
			}
		}
		if patch.ClearSnooze {
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET snoozed_until=NULL WHERE thread_id=$1 AND user_id=$2`, threadID, userID); err != nil {
				return err
			}
		} else if patch.SnoozedUntil != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET snoozed_until=$3, settled_at=NULL WHERE thread_id=$1 AND user_id=$2`, threadID, userID, patch.SnoozedUntil.UTC()); err != nil {
				return err
			}
		}
		if patch.ClearGroup {
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET group_name=NULL WHERE thread_id=$1 AND user_id=$2`, threadID, userID); err != nil {
				return err
			}
		} else if patch.GroupName != nil {
			trimmed := strings.TrimSpace(*patch.GroupName)
			var val any
			if trimmed != "" {
				val = trimmed
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_agent_thread_reads SET group_name=$3 WHERE thread_id=$1 AND user_id=$2`, threadID, userID, val); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `SELECT archived_at, settled_at, snoozed_until, group_name FROM space_agent_thread_reads WHERE thread_id=$1 AND user_id=$2`, threadID, userID).
			Scan(&out.ArchivedAt, &out.SettledAt, &out.SnoozedUntil, &out.GroupName)
	})
	return out, err
}
