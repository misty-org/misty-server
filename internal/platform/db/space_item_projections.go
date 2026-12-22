package db

import (
	"context"
	"database/sql"
)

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
