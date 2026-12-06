package db

import (
	"context"
	"database/sql"
)

func (db *Database) ReorderSpaceProjects(ctx context.Context, userID, spaceID string, ids []string) error {
	if len(ids) == 0 || len(ids) > maxSpaceProjects {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
			return err
		}
		seen := map[string]bool{}
		for position, id := range ids {
			if seen[id] || hidden[id] {
				return ErrSpaceInvalid
			}
			seen[id] = true
			result, err := tx.ExecContext(ctx, `UPDATE space_projects SET position=$3,revision=revision+1,updated_at=now() WHERE space_id=$1 AND id=$2 AND position<>$3`,
				spaceID, id, position)
			if err != nil {
				return err
			}
			if changed, _ := result.RowsAffected(); changed == 0 {
				continue
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "project.updated", id, map[string]any{"project_id": id}); err != nil {
				return err
			}
		}
		return nil
	})
}
