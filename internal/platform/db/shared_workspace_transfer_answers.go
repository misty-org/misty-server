package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// AcceptSharedWorkspaceTransfer atomically moves ownership to the recipient person or team and scopes workspace access.
func (db *Database) AcceptSharedWorkspaceTransfer(
	ctx context.Context,
	userID, spaceID, transferID string,
) (*SharedWorkspace, *SharedWorkspaceTransfer, error) {
	var workspace *SharedWorkspace
	var transfer *SharedWorkspaceTransfer
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var workspaceID, fromUser, toUser, toTeam, status string
		var expiresAt time.Time
		err := tx.QueryRowContext(ctx, `SELECT workspace_id,from_user_id,COALESCE(to_user_id,''),COALESCE(to_team_id,''),status,expires_at
			FROM space_shared_workspace_transfers
			WHERE id=$1 AND space_id=$2 FOR UPDATE`, transferID, spaceID).
			Scan(&workspaceID, &fromUser, &toUser, &toTeam, &status, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSharedTransferNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return ErrSharedTransferNotFound
		}
		if time.Now().After(expiresAt) {
			_, _ = tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers SET status='expired',resolved_at=now() WHERE id=$1`, transferID)
			return ErrSharedTransferExpired
		}
		held, err := holdSharedTx(ctx, tx, spaceID, workspaceID)
		if err != nil {
			return err
		}
		if held.Archived {
			return ErrSpaceInvalid
		}

		if toUser != "" {
			if toUser != userID {
				return ErrSpaceForbidden
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspaces
				SET created_by=$2,owner_team_id=NULL,access_scope='restricted' WHERE id=$1`, held.ID, toUser); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_members WHERE workspace_id=$1`, held.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_teams WHERE workspace_id=$1`, held.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_members(workspace_id,space_id,user_id,added_by)
				VALUES($1,$2,$3,$4) ON CONFLICT(workspace_id,user_id) DO NOTHING`, held.ID, spaceID, toUser, fromUser); err != nil {
				return err
			}
		} else if toTeam != "" {
			if err := teamSpaceTx(ctx, tx, userID, spaceID, toTeam); err != nil {
				return err
			}
			if err := requireTeamAdminTx(ctx, tx, toTeam, userID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspaces
				SET created_by=$2,owner_team_id=$3,access_scope='restricted' WHERE id=$1`, held.ID, userID, toTeam); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_members WHERE workspace_id=$1`, held.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_teams WHERE workspace_id=$1`, held.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_teams(workspace_id,team_id,added_by)
				VALUES($1,$2,$3) ON CONFLICT(workspace_id,team_id) DO NOTHING`, held.ID, toTeam, userID); err != nil {
				return err
			}
		} else {
			return ErrSpaceInvalid
		}

		if err := pruneSharedWorkspaceOutsidersTx(ctx, tx, held.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers
			SET status='accepted',resolved_at=now() WHERE id=$1`, transferID); err != nil {
			return err
		}
		if err := held.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		if workspace, err = sharedWorkspaceTx(ctx, tx, spaceID, held.ID); err != nil {
			return err
		}
		transfer, err = sharedTransferByIDTx(ctx, tx, spaceID, transferID)
		return err
	})
	return workspace, transfer, err
}

// DeclineSharedWorkspaceTransfer lets the recipient user or recipient team admin decline a pending transfer.
func (db *Database) DeclineSharedWorkspaceTransfer(
	ctx context.Context,
	userID, spaceID, transferID string,
) (*SharedWorkspaceTransfer, error) {
	var out *SharedWorkspaceTransfer
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var workspaceID, toUser, toTeam, status string
		var expiresAt time.Time
		err := tx.QueryRowContext(ctx, `SELECT workspace_id,COALESCE(to_user_id,''),COALESCE(to_team_id,''),status,expires_at
			FROM space_shared_workspace_transfers WHERE id=$1 AND space_id=$2 FOR UPDATE`, transferID, spaceID).
			Scan(&workspaceID, &toUser, &toTeam, &status, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSharedTransferNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return ErrSharedTransferNotFound
		}
		if time.Now().After(expiresAt) {
			_, _ = tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers SET status='expired',resolved_at=now() WHERE id=$1`, transferID)
			return ErrSharedTransferExpired
		}
		if toUser != "" {
			if toUser != userID {
				return ErrSpaceForbidden
			}
		} else if toTeam != "" {
			if err := requireTeamAdminTx(ctx, tx, toTeam, userID); err != nil {
				return err
			}
		} else {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers
			SET status='declined',resolved_at=now() WHERE id=$1`, transferID); err != nil {
			return err
		}
		held := &sharedHeld{ID: workspaceID, SpaceID: spaceID}
		if err := held.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedTransferByIDTx(ctx, tx, spaceID, transferID)
		return err
	})
	return out, err
}

// CancelSharedWorkspaceTransfer lets the initiator or current workspace owner/admin cancel a pending transfer.
func (db *Database) CancelSharedWorkspaceTransfer(
	ctx context.Context,
	userID, spaceID, transferID string,
) (*SharedWorkspaceTransfer, error) {
	var out *SharedWorkspaceTransfer
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var workspaceID, fromUser, status string
		var expiresAt time.Time
		err := tx.QueryRowContext(ctx, `SELECT workspace_id,from_user_id,status,expires_at
			FROM space_shared_workspace_transfers WHERE id=$1 AND space_id=$2 FOR UPDATE`, transferID, spaceID).
			Scan(&workspaceID, &fromUser, &status, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSharedTransferNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return ErrSharedTransferNotFound
		}
		if time.Now().After(expiresAt) {
			_, _ = tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers SET status='expired',resolved_at=now() WHERE id=$1`, transferID)
			return ErrSharedTransferExpired
		}
		held, err := holdSharedTx(ctx, tx, spaceID, workspaceID)
		if err != nil {
			return err
		}
		if fromUser != userID {
			if err := held.requireKeeperTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers
			SET status='canceled',resolved_at=now() WHERE id=$1`, transferID); err != nil {
			return err
		}
		if err := held.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedTransferByIDTx(ctx, tx, spaceID, transferID)
		return err
	})
	return out, err
}
