package db

import (
	"context"
	"database/sql"
	"time"
)

// Workbench agent items are the current reader's view, never a change to a
// run, request, queue or conversation. Existing thread organizer requests
// omit ExpectedLastSeq and keep their original semantics.
func (p AgentThreadLifecyclePatch) validTriage() bool {
	if p.ExpectedLastSeq == nil || *p.ExpectedLastSeq < 0 || p.Archived != nil || p.GroupName != nil || p.ClearGroup {
		return false
	}
	if p.Settled != nil {
		return !p.ClearSnooze && p.SnoozedUntil == nil
	}
	if p.ClearSnooze {
		return p.SnoozedUntil == nil
	}
	now := time.Now()
	return p.SnoozedUntil != nil && p.SnoozedUntil.After(now) && !p.SnoozedUntil.After(now.Add(366*24*time.Hour))
}

// agentThreadAccessTx has authorized this reader and locked the exact thread
// row FOR UPDATE. Do not hide new work or a pending approval behind an old
// item. In particular, the same message sequence can acquire a new lease.
func guardAgentItemTx(ctx context.Context, tx *sql.Tx, userID string, thread *agentThreadRow, expected int64) error {
	var last int64
	var archived, busy bool
	err := tx.QueryRowContext(ctx, `SELECT t.last_seq,
		EXISTS(SELECT 1 FROM space_agent_thread_reads WHERE thread_id=t.id AND user_id=$2 AND archived_at IS NOT NULL),
		EXISTS(SELECT 1 FROM space_agent_leases WHERE thread_id=t.id)
			OR EXISTS(SELECT 1 FROM space_agent_queue WHERE thread_id=t.id)
			OR EXISTS(SELECT 1 FROM space_agent_requests WHERE thread_id=t.id AND state='pending' AND expires_at>clock_timestamp())
		FROM space_agent_threads t WHERE t.id=$1`, thread.id, userID).Scan(&last, &archived, &busy)
	if err != nil {
		return err
	}
	if archived || last != expected {
		return ErrAgentRequestStale
	}
	if thread.importing || busy {
		return ErrAgentThreadBusy
	}
	return nil
}
