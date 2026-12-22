package db

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

const itemContentSourceKind = "item_content"

type SpaceItemLimits struct {
	HistoryDays *int64 `json:"history_days"`
}

func spaceItemLimitsTx(ctx context.Context, tx *sql.Tx, spaceID string) (SpaceItemLimits, error) {
	level, err := spaceLevelTx(ctx, tx, spaceID)
	if err != nil || level == nil {
		return SpaceItemLimits{}, err
	}
	return SpaceItemLimits{HistoryDays: level.Limits.HistoryDays}, nil
}

func releaseItemContentStorageTx(ctx context.Context, tx *sql.Tx, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	return asServiceTx(ctx, tx, func() error {
		_, err := tx.ExecContext(ctx, `WITH released AS (
				UPDATE space_storage_contributions SET state='released',released_at=NOW(),updated_at=NOW()
				WHERE source_kind=$1 AND source_id=ANY($2) AND state='active'
				RETURNING space_id,logical_bytes)
			UPDATE space_storage_usage u SET used_bytes=GREATEST(0,u.used_bytes-r.bytes),version=u.version+1,updated_at=NOW()
			FROM (SELECT space_id,sum(logical_bytes) bytes FROM released GROUP BY space_id) r
			WHERE u.space_id=r.space_id`, itemContentSourceKind, pq.Array(itemIDs))
		return err
	})
}
