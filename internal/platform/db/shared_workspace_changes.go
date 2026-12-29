package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// ChangeSharedWorkspace is for whoever made it and whoever looks after the Space. Carrying on after a stop is for
// everyone who takes turns in it.
func (db *Database) ChangeSharedWorkspace(ctx context.Context, userID, spaceID, id string, in SharedWorkspaceChange) (*SharedWorkspace, error) {
	if (in.Setup != nil && !validSharedSetup(*in.Setup)) || (in.EngineID != nil && !sharedEnginePattern.MatchString(*in.EngineID)) ||
		(in.State != nil && *in.State != "active") {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspace
	err := db.inShared(ctx, userID, spaceID, id, func(tx *sql.Tx, w *sharedHeld) error {
		if in.Name != nil || in.Setup != nil || in.EngineID != nil || in.Archived != nil {
			if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		if err := w.applyTx(ctx, tx, userID, in); err != nil {
			return err
		}
		if in.State != nil {
			if _, err := w.readyTx(ctx, tx, userID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspaces SET state='active',stop_reason='',stopped_by_turn='' WHERE id=$1`, w.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_shared_turns SET first_since=NULL,away_since=NULL WHERE workspace_id=$1 AND state='queued'`, w.ID); err != nil {
				return err
			}
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, w.ID)
		return err
	})
	return out, err
}

func (w *sharedHeld) requireKeeperTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if w.CreatedBy == userID {
		return nil
	}
	allowed, err := hasSpacePermissionTx(ctx, tx, userID, w.SpaceID, PermissionSpaceRename)
	if err == nil && !allowed {
		err = ErrSpaceForbidden
	}
	return err
}

func (w *sharedHeld) applyTx(ctx context.Context, tx *sql.Tx, userID string, in SharedWorkspaceChange) error {
	set := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, query, append([]any{w.ID}, args...)...)
		return err
	}
	if in.Name != nil {
		name, err := sharedName(*in.Name)
		if err == nil {
			err = set(`UPDATE space_shared_workspaces SET name=$2 WHERE id=$1`, name)
		}
		if err != nil {
			return err
		}
	}
	if in.Setup != nil {
		setup, err := json.Marshal(append([]SharedStep{}, *in.Setup...))
		if err != nil {
			return err
		}
		// Other steps have to be looked at by everyone again, before they run on their computers.
		if err := set(`UPDATE space_shared_workspaces SET setup_version=setup_version+CASE WHEN setup=$2::jsonb THEN 0 ELSE 1 END,setup=$2::jsonb WHERE id=$1`, string(setup)); err != nil {
			return err
		}
	}
	if in.EngineID != nil && *in.EngineID != w.EngineID {
		if err := errors.Join(set(`UPDATE space_shared_workspaces SET engine_id=$2 WHERE id=$1`, *in.EngineID),
			set(`UPDATE space_shared_members SET agent_ready=false WHERE workspace_id=$1`)); err != nil {
			return err
		}
	}
	if in.Archived == nil || *in.Archived == w.Archived {
		return nil
	}
	if !*in.Archived {
		taken, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_workspaces a JOIN space_shared_workspaces b
			ON b.space_id=a.space_id AND b.repo_url=a.repo_url AND b.branch=a.branch AND b.id<>a.id AND b.archived_at IS NULL WHERE a.id=$1`, w.ID)
		if err != nil {
			return err
		}
		if taken > 0 {
			return ErrSharedConflict
		}
		return set(`UPDATE space_shared_workspaces SET archived_at=NULL WHERE id=$1`)
	}
	ended, err := idsTx(ctx, tx, `UPDATE space_shared_turns SET stop_asked=true,canceled_by=COALESCE(canceled_by,$2),
		finished_at=CASE WHEN state='queued' THEN now() END,state=CASE WHEN state='queued' THEN 'canceled' ELSE state END
		WHERE workspace_id=$1 AND state IN ('queued','running') RETURNING id`, w.ID, userID)
	if err != nil {
		return err
	}
	for _, turnID := range ended {
		if err := w.tellTurnTx(ctx, tx, userID, turnID); err != nil {
			return err
		}
	}
	return set(`UPDATE space_shared_workspaces SET archived_at=now() WHERE id=$1`)
}

// JoinShared saves how far somebody is with joining. Another device can pick the computer. What is ready on it is only
// for that computer to say.
func (db *Database) JoinShared(ctx context.Context, userID, spaceID, id, fromDeviceID string, in SharedProgress) (*SharedWorkspace, error) {
	if !ValidDeviceID(in.DeviceID) {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspace
	err := db.inShared(ctx, userID, spaceID, id, func(tx *sql.Tx, w *sharedHeld) error {
		var usable bool
		err := tx.QueryRowContext(ctx, `SELECT revoked_at IS NULL AND confirmed_at IS NOT NULL AND platform IN ('macos','windows','linux')
			FROM account_devices WHERE user_id=$1 AND device_id=$2`, userID, in.DeviceID).Scan(&usable)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !usable) {
			return ErrDeviceNotConfirmed
		}
		if err != nil {
			return err
		}
		if fromDeviceID != in.DeviceID {
			_, err = tx.ExecContext(ctx, `INSERT INTO space_shared_members(workspace_id,space_id,user_id,device_id) VALUES($1,$2,$3,$4)
				ON CONFLICT(workspace_id,user_id) DO UPDATE SET device_id=EXCLUDED.device_id,project_ready=false,setup_version=0,agent_ready=false
				WHERE space_shared_members.device_id<>EXCLUDED.device_id`, w.ID, spaceID, userID, in.DeviceID)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO space_shared_members(workspace_id,space_id,user_id,device_id,project_ready,setup_version,agent_ready)
				VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(workspace_id,user_id) DO UPDATE SET device_id=EXCLUDED.device_id,
				project_ready=EXCLUDED.project_ready,setup_version=EXCLUDED.setup_version,agent_ready=EXCLUDED.agent_ready`,
				w.ID, spaceID, userID, in.DeviceID, in.ProjectReady, min(max(in.SetupVersion, 0), w.SetupVersion), in.AgentReady)
		}
		if err != nil {
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, w.ID)
		return err
	})
	return out, err
}

func (db *Database) LeaveShared(ctx context.Context, userID, spaceID, id string) error {
	return db.inShared(ctx, userID, spaceID, id, func(tx *sql.Tx, w *sharedHeld) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_members WHERE workspace_id=$1 AND user_id=$2`, w.ID, userID); err != nil {
			return err
		}
		return w.tellTx(ctx, tx, userID, sharedNote{})
	})
}
