package db

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultSpaceAgentThreadPage = 100
	MaxSpaceAgentThreadPage     = 500
)

const (
	AgentRunWorking  = "working"
	AgentRunApproval = "approval"
	AgentRunInput    = "input"
)

var (
	agentRunStates    = map[string]bool{AgentRunWorking: true, AgentRunApproval: true, AgentRunInput: true}
	agentTurnOutcomes = map[string]bool{"done": true, "failed": true, "limited": true, "stopped": true}
	agentPinOrder     = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)
)

type SpaceAgentThread struct {
	TitleBy             *string    `json:"title_by"`
	SessionVersion      int64      `json:"session_version"`
	Imported            bool       `json:"imported"`
	Importing           bool       `json:"importing"`
	CompletedSeq        int64      `json:"completed_seq"`
	ID                  string     `json:"id"`
	ConversationID      string     `json:"conversation_id"`
	AgentID             *string    `json:"agent_id"`
	Title               *string    `json:"title"`
	Main                bool       `json:"main"`
	Open                bool       `json:"open"`
	MakerUserID         string     `json:"maker_user_id"`
	LastSeq             int64      `json:"last_seq"`
	ReadSeq             int64      `json:"read_seq"`
	LeaseUserID         *string    `json:"lease_user_id"`
	LeaseDeviceID       *string    `json:"lease_device_id"`
	EnvironmentRevision int64      `json:"environment_revision"`
	EnvironmentEnabled  bool       `json:"environment_enabled"`
	RunMessageID        *string    `json:"run_message_id"`
	ActiveTurnID        *string    `json:"active_turn_id"`
	ActiveTurnSeq       *int64     `json:"active_turn_seq"`
	RunSenderUserID     *string    `json:"run_sender_user_id"`
	RunState            *string    `json:"run_state"`
	RunStateSince       *time.Time `json:"run_state_since"`
	CanApprove          bool       `json:"can_approve"`
	LastOutcome         *string    `json:"last_outcome"`
	LastOutcomeAt       *time.Time `json:"last_outcome_at"`
	LastOutcomeBy       *string    `json:"last_outcome_by"`
	LimitedUntil        *time.Time `json:"limited_until"`
	LastActivityAt      time.Time  `json:"last_activity_at"`
	Queued              int        `json:"queued"`
	MyQueued            int        `json:"my_queued"`
	PinnedAt            *time.Time `json:"pinned_at"`
	PinOrder            *string    `json:"pin_order"`
	SettledAt           *time.Time `json:"settled_at"`
	ArchivedAt          *time.Time `json:"archived_at"`
	SnoozedUntil        *time.Time `json:"snoozed_until"`
	GroupName           *string    `json:"group_name"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

type SpaceAgentThreadPage struct {
	ArchiveSupported bool               `json:"archive_supported"`
	Threads          []SpaceAgentThread `json:"threads"`
	Next             string             `json:"next,omitempty"`
}

type AgentThreadPin struct {
	ThreadID string     `json:"thread_id"`
	ReadSeq  int64      `json:"read_seq"`
	PinnedAt *time.Time `json:"pinned_at"`
	PinOrder *string    `json:"pin_order"`
}

type spaceAgentThreadCursor struct {
	at time.Time
	id string
}

func EncodeSpaceAgentThreadCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func parseSpaceAgentThreadCursor(raw string) (*spaceAgentThreadCursor, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 512 {
		return nil, ErrSpaceInvalid
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, ErrSpaceInvalid
	}
	stamp, id, found := strings.Cut(string(decoded), "|")
	if !found || id == "" || len(id) > 128 {
		return nil, ErrSpaceInvalid
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return nil, ErrSpaceInvalid
	}
	return &spaceAgentThreadCursor{at: at, id: id}, nil
}

const spaceAgentThreadIndexSQL = `WITH readable AS (
	SELECT c.id, c.agent_id FROM space_conversations c
	 WHERE c.space_id=$2 AND c.kind='agent' AND misty_can_read_space_conversation(c.id, $1)
), idx AS (
	SELECT t.id, t.channel_id, r.agent_id, t.title, t.main, TRUE AS open, t.maker_user_id, t.last_seq,
	       COALESCE(rd.read_seq, 0) AS read_seq, l.user_id AS lease_user_id, l.device_id AS lease_device_id,
	       COALESCE(env.revision,0) AS environment_revision,COALESCE(env.enabled,FALSE) AS environment_enabled,l.message_id,l.turn_id,active.seq AS active_turn_seq,m.sender_user_id AS run_sender_user_id, l.run_state, l.run_state_since,
	       t.last_outcome, t.last_outcome_at, t.last_outcome_by, t.limited_until,
	       GREATEST(t.updated_at, COALESCE(newest.created_at, t.created_at), COALESCE(l.granted_at, t.created_at),
	                COALESCE(t.last_outcome_at, t.created_at)) AS last_activity_at,
	       (SELECT count(*) FROM space_agent_queue q WHERE q.thread_id=t.id) AS queued,
	       (SELECT count(*) FROM space_agent_queue q WHERE q.thread_id=t.id AND q.sender_user_id=$1) AS my_queued,
	       rd.pinned_at, rd.pin_order, rd.settled_at, rd.archived_at, rd.snoozed_until, rd.group_name, t.created_at, t.updated_at,
 t.title_by, t.session_version, t.imported, t.imported AND t.import_done_at IS NULL AS importing,
 LEAST(t.last_seq, active.seq - 1) AS completed_seq
	  FROM space_agent_threads t
	  JOIN readable r ON r.id=t.channel_id
	  LEFT JOIN space_agent_thread_reads rd ON rd.thread_id=t.id AND rd.user_id=$1
	  LEFT JOIN space_agent_environments env ON env.thread_id=t.id
 LEFT JOIN space_agent_leases l ON l.thread_id=t.id
	  LEFT JOIN space_agent_messages m ON m.id=l.message_id
      LEFT JOIN space_agent_messages active ON active.id=l.turn_id
	  LEFT JOIN LATERAL (SELECT mm.created_at FROM space_agent_messages mm WHERE mm.thread_id=t.id
	                      ORDER BY mm.seq DESC LIMIT 1) newest ON TRUE
	 WHERE t.space_id=$2 AND ($6::boolean IS NULL OR (rd.archived_at IS NOT NULL)=$6)
), page AS (
	SELECT * FROM idx
	 WHERE $3::timestamptz IS NULL OR (last_activity_at, id) < ($3::timestamptz, $4::text)
	 ORDER BY last_activity_at DESC, id DESC
	 LIMIT $5
), extra AS (
	SELECT * FROM idx
	 WHERE $3::timestamptz IS NULL AND $6 IS NOT TRUE AND (pinned_at IS NOT NULL OR lease_user_id IS NOT NULL)
	   AND id NOT IN (SELECT id FROM page ORDER BY last_activity_at DESC, id DESC LIMIT ($5 - 1))
)
SELECT TRUE, * FROM page
UNION ALL
SELECT FALSE, * FROM extra
ORDER BY 1 DESC, last_activity_at DESC, id DESC`

func (db *Database) SpaceAgentThreads(ctx context.Context, userID, spaceID, cursor string, limit int) (SpaceAgentThreadPage, error) {
	return db.SpaceAgentThreadsByArchive(ctx, userID, spaceID, cursor, limit, nil)
}

// A nil filter keeps older clients and live job monitors on the full index.
// Filtering happens before pagination so archived pins cannot crowd out other rows.
func (db *Database) SpaceAgentThreadsByArchive(ctx context.Context, userID, spaceID, cursor string, limit int, archived *bool) (SpaceAgentThreadPage, error) {
	page := SpaceAgentThreadPage{Threads: []SpaceAgentThread{}, ArchiveSupported: true}
	after, err := parseSpaceAgentThreadCursor(cursor)
	if err != nil {
		return page, err
	}
	if limit < 0 {
		return page, ErrSpaceInvalid
	}
	if limit == 0 {
		limit = DefaultSpaceAgentThreadPage
	}
	if limit > MaxSpaceAgentThreadPage {
		limit = MaxSpaceAgentThreadPage
	}
	var afterAt *time.Time
	afterID := ""
	if after != nil {
		afterAt, afterID = &after.at, after.id
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, spaceAgentThreadIndexSQL, userID, spaceID, afterAt, afterID, limit+1, archived)
		if err != nil {
			return err
		}
		inPage := 0
		for rows.Next() {
			var thread SpaceAgentThread
			var paged bool
			if err := rows.Scan(&paged, &thread.ID, &thread.ConversationID, &thread.AgentID, &thread.Title, &thread.Main,
				&thread.Open, &thread.MakerUserID, &thread.LastSeq, &thread.ReadSeq, &thread.LeaseUserID, &thread.LeaseDeviceID,
				&thread.EnvironmentRevision, &thread.EnvironmentEnabled, &thread.RunMessageID, &thread.ActiveTurnID, &thread.ActiveTurnSeq, &thread.RunSenderUserID, &thread.RunState, &thread.RunStateSince, &thread.LastOutcome, &thread.LastOutcomeAt,
				&thread.LastOutcomeBy, &thread.LimitedUntil, &thread.LastActivityAt, &thread.Queued, &thread.MyQueued, &thread.PinnedAt, &thread.PinOrder,
				&thread.SettledAt, &thread.ArchivedAt, &thread.SnoozedUntil, &thread.GroupName,
				&thread.CreatedAt, &thread.UpdatedAt, &thread.TitleBy, &thread.SessionVersion, &thread.Imported, &thread.Importing, &thread.CompletedSeq); err != nil {
				rows.Close()
				return err
			}
			if paged {
				inPage++
				if inPage > limit {
					last := page.Threads[len(page.Threads)-1]
					page.Next = EncodeSpaceAgentThreadCursor(last.LastActivityAt, last.ID)
					continue
				}
			}
			page.Threads = append(page.Threads, thread)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		return markApprovableThreadsTx(ctx, tx, userID, spaceID, page.Threads)
	})
	return page, err
}

func markApprovableThreadsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, threads []SpaceAgentThread) error {
	for i := range threads {
		t := &threads[i]
		if t.RunState == nil || *t.RunState == AgentRunWorking || t.RunSenderUserID == nil || *t.RunSenderUserID != userID || t.LeaseUserID == nil || *t.LeaseUserID != userID {
			continue
		}
		allowed, err := actionableAgentRunTx(ctx, tx, userID, spaceID, t.ConversationID, t.ID)
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_requests r JOIN space_agent_leases l ON l.turn_id=r.turn_id
   WHERE l.thread_id=$1 AND l.stopped_by IS NULL AND r.state='pending' AND r.expires_at>clock_timestamp() AND r.actor_id=$2)`, t.ID, userID).Scan(&t.CanApprove); err != nil {
			return err
		}
	}
	return nil
}

func (db *Database) SetAgentThreadPinned(ctx context.Context, userID, spaceID, conversationID, threadID string, pinned bool, order *string) (AgentThreadPin, error) {
	pin := AgentThreadPin{ThreadID: threadID}
	if order != nil && (!pinned || !agentPinOrder.MatchString(*order)) {
		return pin, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false)
		if err != nil {
			return err
		}
		if pinned {
			err = tx.QueryRowContext(ctx, `INSERT INTO space_agent_thread_reads(thread_id,user_id,read_seq,pinned_at,pin_order)
				VALUES($1,$2,0,now(),$3)
				ON CONFLICT(thread_id,user_id) DO UPDATE SET pinned_at=COALESCE(space_agent_thread_reads.pinned_at,now()),
				  pin_order=excluded.pin_order,updated_at=now()
				RETURNING read_seq,pinned_at,pin_order`, threadID, userID, order).Scan(&pin.ReadSeq, &pin.PinnedAt, &pin.PinOrder)
		} else {
			err = tx.QueryRowContext(ctx, `INSERT INTO space_agent_thread_reads(thread_id,user_id,read_seq) VALUES($1,$2,0)
				ON CONFLICT(thread_id,user_id) DO UPDATE SET pinned_at=NULL,pin_order=NULL,updated_at=now()
				RETURNING read_seq,pinned_at,pin_order`, threadID, userID).Scan(&pin.ReadSeq, &pin.PinnedAt, &pin.PinOrder)
		}
		if err != nil {
			return err
		}
		return recordAgentThreadEventTx(ctx, tx, channel, userID, "read.agent_thread", threadID,
			map[string]any{"read_seq": pin.ReadSeq, "pinned_at": pin.PinnedAt, "pin_order": pin.PinOrder})
	})
	return pin, err
}

type AgentRunStateChange struct {
	SpaceID        string    `json:"space_id"`
	ConversationID string    `json:"conversation_id"`
	ThreadID       string    `json:"thread_id"`
	UserID         string    `json:"user_id"`
	State          string    `json:"state"`
	Since          time.Time `json:"since"`
	Changed        bool      `json:"-"`
}

func ValidAgentRunState(state string) bool { return agentRunStates[state] }

func (db *Database) SetAgentRunState(ctx context.Context, userID, connectionID, threadID, state string) (AgentRunStateChange, error) {
	change := AgentRunStateChange{ThreadID: threadID, UserID: userID, State: state}
	if !agentRunStates[state] || connectionID == "" {
		return change, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		spaceID, conversationID, err := agentThreadPlaceTx(ctx, tx, threadID)
		if err != nil {
			return err
		}
		ch, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, true)
		if err != nil {
			return err
		}
		lease, err := heldAgentLeaseTx(ctx, tx, threadID, userID, connectionID)
		if err != nil {
			return err
		}
		if err = validateAgentRunTx(ctx, tx, ch, threadID, lease); err != nil {
			return err
		}
		// A delayed working hint cannot consume an unanswered checkpoint.
		var pending sql.NullString
		if err = tx.QueryRowContext(ctx, `SELECT (SELECT CASE WHEN request_kind='input_request' THEN 'input' ELSE 'approval' END
          FROM space_agent_requests WHERE thread_id=$1 AND message_id=$2 AND state='pending' AND expires_at>clock_timestamp() ORDER BY request_kind='input_request',created_at LIMIT 1)`, threadID, lease.messageID).Scan(&pending); err != nil {
			return err
		}
		if pending.Valid {
			change.State = pending.String
		}
		change.SpaceID, change.ConversationID = spaceID, conversationID
		return setRunStateTx(ctx, tx, &change, connectionID)
	})
	return change, err
}

func cleanAgentTurnOutcome(in AgentTurn) error {
	if in.Outcome == "" && in.LimitedUntil == nil {
		return nil
	}
	if !in.Done || !agentTurnOutcomes[in.Outcome] {
		return ErrSpaceInvalid
	}
	if (in.LimitedUntil != nil) != (in.Outcome == "limited") {
		return ErrSpaceInvalid
	}
	return nil
}

func storeAgentTurnOutcomeTx(ctx context.Context, tx *sql.Tx, channel *agentChannel, userID, threadID, turnID string, lease *agentLease, in AgentTurn) error {
	if !in.Done {
		state, err := checkpointRequestsTx(ctx, tx, threadID, turnID, lease, in)
		if err != nil {
			return err
		}
		if mentionThread(threadID) && state != AgentRunWorking {
			// A one-shot text mention cannot request tools or additional input.
			return ErrSpaceForbidden
		}
		change := AgentRunStateChange{ThreadID: threadID, SpaceID: channel.spaceID, ConversationID: channel.conversationID, UserID: userID, State: state}
		if err := setRunStateTx(ctx, tx, &change, lease.connectionID); err != nil {
			return err
		}
		if state == AgentRunWorking || in.WaitingNotice == nil {
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE space_agent_requests SET notified_at=now()
           WHERE turn_id=$1 AND state='pending' AND expires_at>clock_timestamp() AND notified_at IS NULL`, turnID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n == 0 {
			return err
		}
		var sender string
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(sender_user_id,'') FROM space_agent_messages WHERE id=$1", lease.messageID).Scan(&sender); err != nil {
			return err
		}
		if sender == "" {
			return nil
		}
		if _, _, err := agentThreadAccessTx(ctx, tx, sender, channel.spaceID, channel.conversationID, threadID, false); err != nil {
			if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrProjectNotFound) {
				return nil
			}
			return err
		}
		_, err = EnqueuePushTx(ctx, tx, sender, "", in.WaitingNotice)
		return err
	}
	outcome, limitedUntil := in.Outcome, in.LimitedUntil
	if outcome == "" {
		outcome = "done"
	}
	if lease.stoppedBy.Valid {
		outcome, limitedUntil = "stopped", nil
	}
	if mentionThread(threadID) && outcome == "done" {
		if err := publishMentionReplyTx(ctx, tx, channel, userID, threadID, in.Body); err != nil {
			return err
		}
	}
	var at time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE space_agent_threads SET last_outcome=$2,last_outcome_at=now(),limited_until=$3,
		last_outcome_by=$4 WHERE id=$1 RETURNING last_outcome_at`, threadID, outcome, limitedUntil, userID).Scan(&at); err != nil {
		return err
	}
	notice := in.FinishedNotice
	if outcome != "done" {
		notice = in.StoppedNotice
	}
	if mentionThread(threadID) {
		// The canonical result is a reply on the original chat surface.
		// Never deep-link the synthetic one-shot thread.
		notice = nil
	}
	if _, err := EnqueuePushTx(ctx, tx, lease.userID, "", notice); err != nil {
		return err
	}
	return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.outcome", threadID,
		map[string]any{"outcome": outcome, "outcome_at": at, "limited_until": limitedUntil, "user_id": userID})
}

type AgentThreadLifecyclePatch struct {
	ExpectedLastSeq *int64
	Archived        *bool
	Settled         *bool
	SnoozedUntil    *time.Time
	ClearSnooze     bool
	GroupName       *string
	ClearGroup      bool
}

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

func setRunStateTx(ctx context.Context, tx *sql.Tx, change *AgentRunStateChange, connectionID string) error {
	threadID, userID, state := change.ThreadID, change.UserID, change.State
	spaceID, conversationID := change.SpaceID, change.ConversationID
	var err error
	var current string
	err = tx.QueryRowContext(ctx, `SELECT run_state,run_state_since FROM space_agent_leases
			WHERE thread_id=$1 AND user_id=$2 AND connection_id=$3 FOR UPDATE`, threadID, userID, connectionID).
		Scan(&current, &change.Since)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAgentNotRunner
	}
	if err != nil || current == state {
		return err
	}
	if err := tx.QueryRowContext(ctx, `UPDATE space_agent_leases SET run_state=$2,run_state_since=now(),
			waiting_since=CASE WHEN $2='working' THEN NULL ELSE COALESCE(waiting_since,now()) END
			WHERE thread_id=$1 RETURNING run_state_since`, threadID, state).Scan(&change.Since); err != nil {
		return err
	}
	if state == AgentRunWorking {
		if err := clearWaitingPushTx(ctx, tx, threadID); err != nil {
			return err
		}
	}
	change.Changed = true
	channel := &agentChannel{spaceID: spaceID, conversationID: conversationID}
	return recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.state", threadID,
		map[string]any{"state": state, "since": change.Since, "user_id": userID})
}
