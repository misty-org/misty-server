package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/misty-org/misty-server/internal/projectrepo"
)

const (
	maxLiveBatch        = 64
	maxLivePage         = 1000
	maxLiveUpdateBytes  = 262144
	maxLiveSnapshotSize = 64 << 20
)

var ErrLiveNotYours = errors.New("only the branch's owner writes its live state")

type LiveUpdate struct {
	ID     int64  `json:"id"`
	Epoch  int64  `json:"epoch"`
	Sealed []byte `json:"sealed"`
}

type LiveSnapshot struct {
	CoversID int64  `json:"covers_id"`
	Epoch    int64  `json:"epoch"`
	Sealed   []byte `json:"sealed"`
}

type LiveState struct {
	Snapshot *LiveSnapshot `json:"snapshot,omitempty"`
	Updates  []LiveUpdate  `json:"updates"`
}

type LivePresence struct {
	UserID    string    `json:"user_id"`
	DeviceID  string    `json:"device_id"`
	Epoch     int64     `json:"epoch"`
	Sealed    []byte    `json:"sealed"`
	UpdatedAt time.Time `json:"updated_at"`
}

func sealedEpoch(sealed []byte) (uint64, error) {
	epoch, ok := projectrepo.LiveEpoch(sealed)
	if !ok {
		return 0, ErrSpaceInvalid
	}
	return epoch, nil
}

func requireLiveWriterTx(ctx context.Context, tx *sql.Tx, actorID, deviceID, projectID, branch string) (*projectMember, error) {
	if branch == projectrepo.MainBranch || !projectrepo.ValidBranchName(branch) {
		return nil, ErrLiveNotYours
	}
	member, err := projectMemberTx(ctx, tx, projectID, actorID)
	if err != nil {
		return nil, err
	}
	if _, err := confirmedDeviceKeyTx(ctx, tx, actorID, deviceID); err != nil {
		return nil, err
	}
	state, err := branchStateTx(ctx, tx, projectID, branch, false)
	if err != nil {
		return nil, err
	}
	if state.Exists && state.OwnerUserID != actorID {
		return nil, ErrLiveNotYours
	}
	if !state.Exists && projectrepo.BranchOwner(branch) != member.username {
		return nil, ErrLiveNotYours
	}
	return member, nil
}

func (db *Database) AppendLiveUpdates(ctx context.Context, actorID, deviceID, projectID, branch string, sealed [][]byte) (int64, error) {
	if len(sealed) == 0 || len(sealed) > maxLiveBatch {
		return 0, ErrSpaceInvalid
	}
	var last int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := requireLiveWriterTx(ctx, tx, actorID, deviceID, projectID, branch)
		if err != nil {
			return err
		}
		for _, update := range sealed {
			if len(update) == 0 || len(update) > maxLiveUpdateBytes {
				return ErrSpaceInvalid
			}
			epoch, err := sealedEpoch(update)
			if err != nil {
				return err
			}
			if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO project_live_updates(project_id,branch,epoch,sealed,user_id,device_id)
				VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, projectID, branch, int64(epoch), update, actorID, deviceID).Scan(&last); err != nil {
				return err
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.live", projectID,
			map[string]any{"project_id": projectID, "branch": branch, "id": last})
		return err
	})
	return last, err
}

func (db *Database) PutLiveSnapshot(ctx context.Context, actorID, deviceID, projectID, branch string, coversID int64, sealed []byte) error {
	if coversID < 0 || len(sealed) == 0 || len(sealed) > maxLiveSnapshotSize {
		return ErrSpaceInvalid
	}
	epoch, err := sealedEpoch(sealed)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireLiveWriterTx(ctx, tx, actorID, deviceID, projectID, branch); err != nil {
			return err
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		var newest int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM project_live_updates WHERE project_id=$1 AND branch=$2`,
			projectID, branch).Scan(&newest); err != nil {
			return err
		}
		if coversID > newest {
			return ErrSpaceInvalid
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO project_live_snapshots(project_id,branch,covers_id,epoch,sealed) VALUES($1,$2,$3,$4,$5)
			ON CONFLICT(project_id,branch) DO UPDATE SET covers_id=EXCLUDED.covers_id,epoch=EXCLUDED.epoch,sealed=EXCLUDED.sealed,updated_at=now()
			WHERE project_live_snapshots.covers_id<=EXCLUDED.covers_id`, projectID, branch, coversID, int64(epoch), sealed)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSpaceConflict
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM project_live_updates WHERE project_id=$1 AND branch=$2 AND id<=$3`, projectID, branch, coversID)
		return err
	})
}

func (db *Database) LiveBranch(ctx context.Context, actorID, projectID, branch string, since int64) (LiveState, error) {
	state := LiveState{Updates: []LiveUpdate{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		var snapshot LiveSnapshot
		err := tx.QueryRowContext(ctx, `SELECT covers_id,epoch,sealed FROM project_live_snapshots WHERE project_id=$1 AND branch=$2`,
			projectID, branch).Scan(&snapshot.CoversID, &snapshot.Epoch, &snapshot.Sealed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && since < snapshot.CoversID {
			state.Snapshot = &snapshot
			since = snapshot.CoversID
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,epoch,sealed FROM project_live_updates WHERE project_id=$1 AND branch=$2 AND id>$3
			ORDER BY id LIMIT $4`, projectID, branch, since, maxLivePage)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var update LiveUpdate
			if err := rows.Scan(&update.ID, &update.Epoch, &update.Sealed); err != nil {
				return err
			}
			state.Updates = append(state.Updates, update)
		}
		return rows.Err()
	})
	return state, err
}

func (db *Database) PutLivePresence(ctx context.Context, actorID, deviceID, projectID string, sealed []byte) error {
	if len(sealed) == 0 || len(sealed) > 8192 {
		return ErrSpaceInvalid
	}
	epoch, err := sealedEpoch(sealed)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		if _, err := confirmedDeviceKeyTx(ctx, tx, actorID, deviceID); err != nil {
			return err
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_live_presence(project_id,user_id,device_id,epoch,sealed) VALUES($1,$2,$3,$4,$5)
			ON CONFLICT(project_id,user_id,device_id) DO UPDATE SET epoch=EXCLUDED.epoch,sealed=EXCLUDED.sealed,updated_at=now()`,
			projectID, actorID, deviceID, int64(epoch), sealed); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.presence", projectID,
			map[string]any{"project_id": projectID, "user_id": actorID})
		return err
	})
}

func (db *Database) ClearLivePresence(ctx context.Context, actorID, deviceID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `DELETE FROM project_live_presence l USING space_projects p
			WHERE l.user_id=$1 AND l.device_id=$2 AND p.id=l.project_id RETURNING l.project_id,p.space_id`, actorID, deviceID)
		if err != nil {
			return err
		}
		type cleared struct{ projectID, spaceID string }
		var gone []cleared
		for rows.Next() {
			var item cleared
			if err := rows.Scan(&item.projectID, &item.spaceID); err != nil {
				rows.Close()
				return err
			}
			gone = append(gone, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_live_presence WHERE user_id=$1 AND device_id=$2`, actorID, deviceID); err != nil {
			return err
		}
		for _, item := range gone {
			if _, err := recordSpaceEventTx(ctx, tx, item.spaceID, actorID, "project.presence", item.projectID,
				map[string]any{"project_id": item.projectID, "user_id": actorID}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) LivePresence(ctx context.Context, actorID, projectID string) ([]LivePresence, error) {
	out := []LivePresence{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.user_id,p.device_id,p.epoch,p.sealed,p.updated_at FROM project_live_presence p
			JOIN project_members m ON m.project_id=p.project_id AND m.user_id=p.user_id
			WHERE p.project_id=$1 ORDER BY p.user_id,p.device_id`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var presence LivePresence
			if err := rows.Scan(&presence.UserID, &presence.DeviceID, &presence.Epoch, &presence.Sealed, &presence.UpdatedAt); err != nil {
				return err
			}
			out = append(out, presence)
		}
		return rows.Err()
	})
	return out, err
}
