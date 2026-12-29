package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"
)

const taskRankDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const (
	maxTaskRankLength = 64
	// Going halfway to the end each time would use up a rank after a few hundred tasks. A task put at the end or the top
	// of a list is one step further instead, counted in the first digits: enough for hundreds of millions of tasks.
	taskRankHead = 8
	taskRankStep = 62 * 62 * 62
)

func taskRankDigit(c byte) int { return strings.IndexByte(taskRankDigits, c) }

func taskRankBetween(before, after string) string {
	if after != "" && before >= after {
		after = ""
	}
	rank := ""
	switch {
	case after == "" && before != "":
		rank = taskRankHeadOf(taskRankPlace(before) + taskRankStep)
	case before == "" && after != "":
		rank = taskRankHeadOf(taskRankPlace(after) - taskRankStep)
	}
	if rank == "" {
		rank = taskRankMidpoint(before, after)
	}
	if len(rank) > maxTaskRankLength {
		return ""
	}
	return rank
}

// taskRankPlace reads the first digits of a rank as a number.
func taskRankPlace(rank string) int64 {
	place := int64(0)
	for n := range taskRankHead {
		place *= int64(len(taskRankDigits))
		if n < len(rank) {
			place += int64(taskRankDigit(rank[n]))
		}
	}
	return place
}

// taskRankHeadOf writes such a number as a rank, or nothing when it lies outside of what the digits hold.
func taskRankHeadOf(place int64) string {
	digits := make([]byte, taskRankHead)
	for n := len(digits) - 1; n >= 0; n-- {
		digits[n] = taskRankDigits[max(place, 0)%int64(len(taskRankDigits))]
		place /= int64(len(taskRankDigits))
	}
	if place != 0 {
		return ""
	}
	return strings.TrimRight(string(digits), "0")
}

// taskRanksApart are ranks for a whole list, a step from each other and as far from both ends.
func taskRanksApart(count int) []string {
	place := taskRankPlace(taskRankMidpoint("", "")) - int64(count/2)*taskRankStep
	ranks := make([]string, count)
	for n := range ranks {
		ranks[n] = taskRankHeadOf(place + int64(n)*taskRankStep)
	}
	return ranks
}

func taskRankMidpoint(low, high string) string {
	if high != "" {
		shared := 0
		for shared < len(high) {
			digit := byte('0')
			if shared < len(low) {
				digit = low[shared]
			}
			if digit != high[shared] {
				break
			}
			shared++
		}
		if shared > 0 {
			rest := ""
			if shared < len(low) {
				rest = low[shared:]
			}
			return high[:shared] + taskRankMidpoint(rest, high[shared:])
		}
	}
	lowDigit, highDigit := 0, len(taskRankDigits)
	if low != "" {
		lowDigit = taskRankDigit(low[0])
	}
	if high != "" {
		highDigit = taskRankDigit(high[0])
	}
	if highDigit-lowDigit > 1 {
		return string(taskRankDigits[(lowDigit+highDigit)/2])
	}
	if len(high) > 1 {
		return high[:1]
	}
	rest := ""
	if len(low) > 1 {
		rest = low[1:]
	}
	return string(taskRankDigits[lowDigit]) + taskRankMidpoint(rest, "")
}

// taskRankAfterTx is the place below another task of the list, or at its top.
func taskRankAfterTx(ctx context.Context, tx *sql.Tx, teamID, status, afterID, selfID string) (string, error) {
	return roomForTaskTx(ctx, tx, teamID, status, func() (string, error) { return taskRankBelowTx(ctx, tx, teamID, status, afterID, selfID) })
}

// taskRankLastTx is the place at the end of the list.
func taskRankLastTx(ctx context.Context, tx *sql.Tx, teamID, status string) (string, error) {
	return roomForTaskTx(ctx, tx, teamID, status, func() (string, error) {
		var last string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND archived_at IS NULL`,
			teamID, status).Scan(&last)
		return taskRankBetween(last, ""), err
	})
}

// roomForTaskTx finds a place. When there is none left between two tasks, it spreads the whole list out and looks again.
func roomForTaskTx(ctx context.Context, tx *sql.Tx, teamID, status string, find func() (string, error)) (string, error) {
	rank, err := find()
	if err != nil || rank != "" {
		return rank, err
	}
	if err := spreadTasksTx(ctx, tx, teamID, status); err != nil {
		return "", err
	}
	if rank, err = find(); err == nil && rank == "" {
		err = ErrSpaceConflict
	}
	return rank, err
}

// spreadTasksTx gives every task of a list a new place with room around it, in the order they have.
func spreadTasksTx(ctx context.Context, tx *sql.Tx, teamID, status string) error {
	if err := lockTx(ctx, tx, "task-ranks:"+teamID); err != nil {
		return err
	}
	ids, err := idsTx(ctx, tx, `SELECT id FROM space_tasks WHERE team_id=$1 AND status=$2 ORDER BY rank,id`, teamID, status)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks t SET rank=place.rank FROM unnest($1::text[],$2::text[]) AS place(id,rank) WHERE t.id=place.id`,
		pq.Array(ids), pq.Array(taskRanksApart(len(ids)))); err != nil {
		return err
	}
	var spaceID string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_teams WHERE id=$1`, teamID).Scan(&spaceID); err != nil {
		return err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, "", "task.reordered", teamID, map[string]any{"team_id": teamID, "status": status})
	return err
}

func taskRankBelowTx(ctx context.Context, tx *sql.Tx, teamID, status, afterID, selfID string) (string, error) {
	var low, high string
	if afterID == "" {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND id<>$3 AND archived_at IS NULL`,
			teamID, status, selfID).Scan(&high)
		if err != nil {
			return "", err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT rank FROM space_tasks WHERE team_id=$1 AND id=$2`, teamID, afterID).Scan(&low)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrSpaceInvalid
		}
		if err != nil {
			return "", err
		}
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND id<>$3 AND rank>$4 AND archived_at IS NULL`,
			teamID, status, selfID, low).Scan(&high)
		if err != nil {
			return "", err
		}
	}
	return taskRankBetween(low, high), nil
}
