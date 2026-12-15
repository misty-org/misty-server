package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/lib/pq"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	pushLease       = 2 * time.Minute
	MaxPushAttempts = 8
)

type PushMessage interface {
	PushCode() string
	PushThread() string
	PushCollapse() string
	PushKinds() []string
	PushExpiry() time.Duration
	json.Marshaler
}

type DuePush struct {
	ID          int64
	TargetID    string
	UserID      string
	Kind        string
	Environment string
	ThreadID    string
	Platform    string
	Code        string
	Attempts    int
	Body        json.RawMessage
	ExpiresAt   time.Time
	Token       string
	Endpoint    string
	P256DH      string
	Auth        string
}

func (db *Database) EnqueuePush(ctx context.Context, userID, exceptSessionHash string, message PushMessage) (int, error) {
	queued := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		queued, err = EnqueuePushTx(ctx, tx, userID, exceptSessionHash, message)
		return err
	})
	return queued, err
}

func EnqueuePushTx(ctx context.Context, tx *sql.Tx, userID, exceptSessionHash string, message PushMessage) (int, error) {
	if userID == "" || message == nil {
		return 0, nil
	}
	body, err := message.MarshalJSON()
	if err != nil {
		return 0, err
	}
	kinds := message.PushKinds()
	expiry := message.PushExpiry()
	if len(kinds) == 0 || expiry <= 0 || message.PushCode() == "" || message.PushCollapse() == "" || len(body) > 4096 {
		return 0, ErrPushTargetInvalid
	}
	result, err := tx.ExecContext(ctx, `WITH targets AS (
			SELECT t.id FROM session_push_targets t JOIN sessions s ON s.token_hash=t.session_hash
			WHERE t.user_id=$1 AND s.user_id=$1 AND t.session_hash<>$2 AND t.kind=ANY($3)
				AND s.expires_at>now() AND s.last_used_at>now()-make_interval(secs => $8)
				AND ($6 NOT IN ('turn.waiting','turn.finished','turn.stopped','turn.running','direct','mention','queue.ready') OR NOT EXISTS (
                    SELECT 1 FROM session_push_filters f WHERE f.session_hash=t.session_hash AND
                    (f.spaces='off' OR ($7::jsonb->>'space')=ANY(f.muted)
                    OR (($7::jsonb->>'space')||'/'||($7::jsonb->>'channel'))=ANY(f.muted))))
                AND CASE t.kind
					WHEN 'apns_activity' THEN $4<>'' AND t.thread_id=$4
					WHEN 'apns_start' THEN $4<>'' AND NOT EXISTS (SELECT 1 FROM session_push_targets a
						WHERE a.session_hash=t.session_hash AND a.kind='apns_activity' AND a.thread_id=$4)
					ELSE true END
		), replaced AS (
			DELETE FROM push_outbox o USING targets WHERE o.target_id=targets.id AND o.collapse=$5
				AND (o.lease_until IS NULL OR o.lease_until<now())
		)
		INSERT INTO push_outbox(target_id,code,collapse,body,expires_at)
		SELECT id,$6,$5,$7::jsonb,now()+make_interval(secs => $9) FROM targets`,
		userID, exceptSessionHash, pq.Array(kinds), message.PushThread(), message.PushCollapse(), message.PushCode(),
		string(body), accounts.SessionIdleTTL.Seconds(), expiry.Seconds())
	if err != nil {
		return 0, err
	}
	rows, err := result.RowsAffected()
	return int(rows), err
}

func clearWaitingPushTx(ctx context.Context, tx *sql.Tx, thread string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM push_outbox WHERE code='turn.waiting' AND collapse='turn:'||$1`, thread)
	return err
}

func (db *Database) ClaimDuePushes(ctx context.Context, limit int) ([]DuePush, error) {
	due := []DuePush{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_outbox o WHERE o.expires_at<=now() OR o.attempts>=$1
			OR NOT EXISTS (SELECT 1 FROM session_push_targets t JOIN sessions s ON s.token_hash=t.session_hash
				WHERE t.id=o.target_id AND s.user_id=t.user_id AND s.expires_at>now()
					AND s.last_used_at>now()-make_interval(secs => $2)
					AND (COALESCE(o.body->>'channel','') IN ('','everyone')
						OR misty_can_read_space_conversation(o.body->>'channel', t.user_id)
               OR EXISTS (SELECT FROM space_agent_threads a JOIN personal_agent_identities p ON p.id=a.personal_agent_id
                  WHERE a.id=o.body->>'thread' AND a.channel_id=o.body->>'channel' AND a.space_id=o.body->>'space' AND p.owner_id=t.user_id)
               OR (o.code='direct' AND o.body->>'space'='global' AND EXISTS(
                   SELECT FROM global_chat_members gm JOIN global_chats c ON c.id=gm.chat_id
                   WHERE gm.chat_id=o.body->>'channel' AND gm.user_id=t.user_id AND gm.read_seq<c.last_seq
                   AND NOT EXISTS(SELECT FROM global_chat_members other JOIN user_blocks b
                     ON (b.blocker_id=gm.user_id AND b.blocked_id=other.user_id) OR (b.blocker_id=other.user_id AND b.blocked_id=gm.user_id)
                     WHERE other.chat_id=gm.chat_id))))
               AND (o.code<>'turn.waiting' OR o.body->>'channel'='everyone' OR EXISTS (
                 SELECT FROM space_agent_requests r JOIN space_agent_leases l ON l.thread_id=r.thread_id AND l.message_id=r.message_id
                 WHERE r.thread_id=o.body->>'thread' AND r.actor_id=t.user_id AND r.state='pending' AND r.expires_at>clock_timestamp()))
               AND (o.code NOT IN ('turn.waiting','turn.finished','turn.stopped','turn.running','direct','mention','queue.ready') OR NOT EXISTS (
                 SELECT FROM session_push_filters f WHERE f.session_hash=t.session_hash AND
                 (f.spaces='off' OR (o.body->>'space')=ANY(f.muted)
                  OR ((o.body->>'space')||'/'||(o.body->>'channel'))=ANY(f.muted)))))`,
			MaxPushAttempts, accounts.SessionIdleTTL.Seconds()); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `UPDATE push_outbox o SET lease_until=now()+make_interval(secs => $2),attempts=o.attempts+1
			FROM session_push_targets t JOIN sessions s ON s.token_hash=t.session_hash
			WHERE t.id=o.target_id AND o.id IN (SELECT id FROM push_outbox
				WHERE send_after<=now() AND (lease_until IS NULL OR lease_until<now())
				ORDER BY send_after, id LIMIT $1 FOR UPDATE SKIP LOCKED)
			RETURNING o.id,o.target_id,t.user_id,t.kind,t.environment,t.thread_id,s.platform,o.code,o.attempts,o.body,o.expires_at,t.secret`,
			limit, pushLease.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var push DuePush
			var body, sealed []byte
			if err := rows.Scan(&push.ID, &push.TargetID, &push.UserID, &push.Kind, &push.Environment, &push.ThreadID, &push.Platform,
				&push.Code, &push.Attempts, &body, &push.ExpiresAt, &sealed); err != nil {
				return err
			}
			plain, err := db.openAtRest("session_push_targets", "secret", push.TargetID, sealed)
			if err != nil {
				continue
			}
			var secret pushSecret
			if err := json.Unmarshal(plain, &secret); err != nil {
				log.Printf("push target %s holds an unreadable secret", push.TargetID)
				continue
			}
			push.Body = json.RawMessage(body)
			push.Token, push.Endpoint, push.P256DH, push.Auth = secret.Token, secret.Endpoint, secret.P256DH, secret.Auth
			due = append(due, push)
		}
		return rows.Err()
	})
	return due, err
}

func (db *Database) PushSent(ctx context.Context, id int64) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM push_outbox WHERE id=$1`, id)
		return err
	})
}

func (db *Database) PushRetry(ctx context.Context, id int64, after time.Duration) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE push_outbox SET lease_until=NULL,send_after=now()+make_interval(secs => $2) WHERE id=$1`,
			id, max(after, time.Second).Seconds())
		return err
	})
}

func (db *Database) RemovePushTarget(ctx context.Context, targetID string) error {
	if targetID == "" {
		return errors.New("no push target")
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM session_push_targets WHERE id=$1`, targetID)
		return err
	})
}

const pushWorkerDeadline = `SELECT min(GREATEST(send_after, COALESCE(lease_until, send_after))) FROM push_outbox`
