package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/lib/pq"
)

const (
	callSettleGrace    = 30 * time.Second
	callSessionsKept   = 100 * 24 * time.Hour
	callRoomMaxLength  = 512
	callPersonMaxIDLen = 128
)

type CallAllowance struct {
	Allowed        bool
	MaxVideoHeight *int64
}

func callSecondsTx(ctx context.Context, tx *sql.Tx, userID string, start time.Time) (int64, error) {
	var seconds int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(GREATEST(0, floor(extract(epoch FROM
			LEAST(COALESCE(left_at, now()), now()) - GREATEST(joined_at, $2))))),0)::bigint
		FROM account_call_sessions WHERE user_id=$1 AND COALESCE(left_at, now()) > $2`, userID, start).Scan(&seconds)
	return seconds, err
}

func (db *Database) CallAllowanceFor(ctx context.Context, userID string) (CallAllowance, error) {
	var allowance CallAllowance
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		limits, _, err := accountControlsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		allowance.MaxVideoHeight = limits.CallVideoHeight
		if limits.CallSeconds == nil {
			allowance.Allowed = true
			return nil
		}
		start, err := usagePeriodStartTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		used, err := callSecondsTx(ctx, tx, userID, start)
		allowance.Allowed = used < *limits.CallSeconds
		return err
	})
	return allowance, err
}

func validCallParticipant(room, participant, userID string) bool {
	return room != "" && len(room) <= callRoomMaxLength && participant != "" && len(participant) <= callPersonMaxIDLen && userID != ""
}

func (db *Database) CallJoined(ctx context.Context, room, participant, userID string, joinedAt time.Time) error {
	if !validCallParticipant(room, participant, userID) {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO account_call_sessions(room,participant_sid,user_id,joined_at)
			SELECT $1,$2,$3,$4 WHERE EXISTS(SELECT 1 FROM users WHERE id=$3)
			ON CONFLICT(room,participant_sid) DO NOTHING`, room, participant, userID, joinedAt.UTC())
		return err
	})
}

func (db *Database) CallLeft(ctx context.Context, room, participant, userID string, joinedAt, leftAt time.Time) error {
	if !validCallParticipant(room, participant, userID) {
		return nil
	}
	if joinedAt.IsZero() || joinedAt.After(leftAt) {
		joinedAt = leftAt
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE account_call_sessions SET left_at=GREATEST(joined_at,$3)
			WHERE room=$1 AND participant_sid=$2 AND left_at IS NULL`, room, participant, leftAt.UTC())
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed > 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_call_sessions(room,participant_sid,user_id,joined_at,left_at)
			SELECT $1,$2,$3,$4,$5 WHERE EXISTS(SELECT 1 FROM users WHERE id=$3)
			ON CONFLICT(room,participant_sid) DO NOTHING`, room, participant, userID, joinedAt.UTC(), leftAt.UTC())
		return err
	})
}

func (db *Database) CallRoomEnded(ctx context.Context, room string, at time.Time) error {
	if room == "" {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE account_call_sessions SET left_at=GREATEST(joined_at,$2)
			WHERE room=$1 AND left_at IS NULL`, room, at.UTC())
		return err
	})
}

func (db *Database) CallRoomsOpen(ctx context.Context, rooms []string, listedAt time.Time) error {
	rooms = append([]string{}, rooms...)
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE account_call_sessions SET left_at=GREATEST(joined_at,$2)
			WHERE left_at IS NULL AND joined_at < $3 AND NOT (room = ANY($1))`,
			pq.Array(rooms), listedAt.UTC(), listedAt.Add(-callSettleGrace).UTC()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM account_call_sessions WHERE left_at < $1`, listedAt.Add(-callSessionsKept).UTC())
		return err
	})
}

func (db *Database) CallRoomParticipants(ctx context.Context, room string, participants []string, listedAt time.Time) error {
	if room == "" {
		return nil
	}
	participants = append([]string{}, participants...)
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE account_call_sessions SET left_at=GREATEST(joined_at,$3)
			WHERE room=$1 AND left_at IS NULL AND joined_at < $4 AND NOT (participant_sid = ANY($2))`,
			room, pq.Array(participants), listedAt.UTC(), listedAt.Add(-callSettleGrace).UTC())
		return err
	})
}
