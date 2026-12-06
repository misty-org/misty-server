package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/misty-org/misty-server/internal/collab"
)

const maxSealedRoomUpdates = 5000

var _ collab.SealedStore = (*CollabStore)(nil)

func (db *Database) CollabSealedAccess(ctx context.Context, spaceID, projectID, artifactID, userID string) (bool, bool, error) {
	read, write := false, false
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		active, err := collabSpaceActiveTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if !active {
			return ErrSpaceNotFound
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		member, err := projectMemberTx(ctx, tx, projectID, userID)
		if errors.Is(err, ErrProjectNotFound) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		if member.spaceID != spaceID {
			return ErrProjectNotFound
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if artifact.ProjectID != projectID {
			return ErrArtifactNotFound
		}
		read = true
		write, err = hasSpacePermissionTx(ctx, tx, userID, spaceID, PermissionArtifactsWrite)
		return err
	})
	return read, write, err
}

func (s *CollabStore) SealedEpochs(ctx context.Context, projectID string) (collab.SealedEpochs, error) {
	var epochs collab.SealedEpochs
	err := s.db.serviceTx(ctx, func(tx *sql.Tx) error {
		var current, minimum int64
		if err := tx.QueryRowContext(ctx, `SELECT epoch,min_epoch FROM project_key_state WHERE project_id=$1`, projectID).Scan(&current, &minimum); err != nil {
			return err
		}
		epochs = collab.SealedEpochs{Min: uint64(max(minimum, 0)), Current: uint64(max(current, 0))}
		return nil
	})
	return epochs, err
}

func sealedRoomProjectTx(ctx context.Context, tx *sql.Tx, roomID, projectID string) error {
	var options []byte
	if err := tx.QueryRowContext(ctx, `SELECT options FROM collab_rooms WHERE id=$1 AND NOT purged`, roomID).Scan(&options); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return collab.ErrNoRoom
		}
		return err
	}
	stored := collab.ParseStoredOptions(options)
	if !stored.Sealed || stored.Project != projectID {
		return collab.ErrNoRoom
	}
	return nil
}

func sealedEpochTx(ctx context.Context, tx *sql.Tx, projectID string, epoch uint64) error {
	err := requireWritableEpochTx(ctx, tx, projectID, epoch)
	if errors.Is(err, ErrEpochRefused) || errors.Is(err, sql.ErrNoRows) {
		return collab.ErrSealedEpoch
	}
	return err
}

func (s *CollabStore) AppendSealed(ctx context.Context, roomID, projectID string, epoch uint64, sealed []byte) (int64, error) {
	if len(sealed) == 0 || len(sealed) > collab.MaxSealedUpdateBytes {
		return 0, ErrSpaceInvalid
	}
	var id int64
	err := s.db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := sealedRoomProjectTx(ctx, tx, roomID, projectID); err != nil {
			return err
		}
		if err := sealedEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO collab_sealed_updates(room_id,project_id,epoch,sealed) VALUES($1,$2,$3,$4) RETURNING id`,
			roomID, projectID, int64(epoch), sealed).Scan(&id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE collab_rooms SET updated_at=NOW() WHERE id=$1`, roomID)
		return err
	})
	return id, err
}

func (s *CollabStore) PutSealedSnapshot(ctx context.Context, roomID, projectID string, covers int64, epoch uint64, sealed []byte) error {
	if covers < 0 || len(sealed) == 0 || len(sealed) > collab.MaxSealedSnapshotBytes {
		return ErrSpaceInvalid
	}
	return s.db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := sealedRoomProjectTx(ctx, tx, roomID, projectID); err != nil {
			return err
		}
		if err := sealedEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		var newest int64
		if err := tx.QueryRowContext(ctx, `SELECT GREATEST(
				COALESCE((SELECT max(id) FROM collab_sealed_updates WHERE room_id=$1),0),
				COALESCE((SELECT covers_id FROM collab_sealed_snapshots WHERE room_id=$1),0))`, roomID).Scan(&newest); err != nil {
			return err
		}
		if covers > newest {
			return ErrSpaceInvalid
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO collab_sealed_snapshots(room_id,project_id,covers_id,epoch,sealed) VALUES($1,$2,$3,$4,$5)
			ON CONFLICT(room_id) DO UPDATE SET covers_id=EXCLUDED.covers_id,epoch=EXCLUDED.epoch,sealed=EXCLUDED.sealed,updated_at=now()
			WHERE collab_sealed_snapshots.covers_id<=EXCLUDED.covers_id`, roomID, projectID, covers, int64(epoch), sealed)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSpaceConflict
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM collab_sealed_updates WHERE room_id=$1 AND id<=$2`, roomID, covers)
		return err
	})
}

func (s *CollabStore) SealedState(ctx context.Context, roomID string) (collab.SealedState, error) {
	state := collab.SealedState{Updates: []collab.SealedUpdate{}}
	err := s.db.serviceTx(ctx, func(tx *sql.Tx) error {
		since := int64(0)
		var snapshot collab.SealedSnapshot
		err := tx.QueryRowContext(ctx, `SELECT covers_id,sealed FROM collab_sealed_snapshots WHERE room_id=$1`, roomID).
			Scan(&snapshot.Covers, &snapshot.Sealed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			state.Snapshot = &snapshot
			since = snapshot.Covers
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,sealed FROM collab_sealed_updates WHERE room_id=$1 AND id>$2 ORDER BY id LIMIT $3`,
			roomID, since, maxSealedRoomUpdates)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var update collab.SealedUpdate
			if err := rows.Scan(&update.ID, &update.Sealed); err != nil {
				return err
			}
			state.Updates = append(state.Updates, update)
		}
		return rows.Err()
	})
	return state, err
}
