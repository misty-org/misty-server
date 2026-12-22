package db

import (
	"context"
	"database/sql"
	"sort"

	"github.com/lib/pq"
)

func lockSocialActorsTx(ctx context.Context, tx *sql.Tx, ids ...string) error {
	sort.Strings(ids)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('social:'||$1,0))`, id); err != nil {
			return err
		}
	}
	return nil
}

func requireUnblockedGroupTx(ctx context.Context, tx *sql.Tx, users []string) error {
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM user_blocks WHERE blocker_id=ANY($1) AND blocked_id=ANY($1))`, pq.Array(users)).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrSpaceForbidden
	}
	return nil
}

func disconnectSocialPairTx(_ context.Context, _ *sql.Tx, _, _ string) error {
	return nil
}
