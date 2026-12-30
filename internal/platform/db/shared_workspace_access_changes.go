package db

import (
	"context"
	"database/sql"
	"strings"
)

func (db *Database) SetSharedWorkspaceScope(ctx context.Context, userID, spaceID, workspaceID, scope string, teamIDs []string) (*SharedWorkspaceAccess, error) {
	if !validSharedAccessScope(scope) {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		var validTeams []string
		if teamIDs != nil {
			var err error
			validTeams, err = validateSharedTeamListTx(ctx, tx, userID, spaceID, teamIDs)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspaces SET access_scope=$2 WHERE id=$1`, w.ID, scope); err != nil {
			return err
		}
		w.AccessScope = scope
		if scope == SharedAccessScopeRestricted && w.CreatedBy != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_members(workspace_id,space_id,user_id,added_by)
				SELECT $1,$2,$3,$4 FROM space_members WHERE space_id=$2 AND user_id=$3
				ON CONFLICT(workspace_id,user_id) DO NOTHING`, w.ID, spaceID, w.CreatedBy, userID); err != nil {
				return err
			}
		}
		if teamIDs != nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_teams WHERE workspace_id=$1`, w.ID); err != nil {
				return err
			}
			for _, teamID := range validTeams {
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_teams(workspace_id,team_id,added_by)
					VALUES($1,$2,$3) ON CONFLICT(workspace_id,team_id) DO NOTHING`, w.ID, teamID, userID); err != nil {
					return err
				}
			}
		}
		if scope == SharedAccessScopeRestricted {
			if err := pruneSharedWorkspaceOutsidersTx(ctx, tx, w.ID); err != nil {
				return err
			}
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}

func (db *Database) AddSharedWorkspaceTeam(ctx context.Context, userID, spaceID, workspaceID, teamID string) (*SharedWorkspaceAccess, error) {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		valid, err := validateSharedTeamListTx(ctx, tx, userID, spaceID, []string{teamID})
		if err != nil {
			return err
		}
		if len(valid) == 0 {
			return ErrSpaceInvalid
		}
		count, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_workspace_teams WHERE workspace_id=$1`, w.ID)
		if err != nil {
			return err
		}
		if count >= maxSharedAccessTeams {
			return ErrSpaceLimit
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_teams(workspace_id,team_id,added_by)
			VALUES($1,$2,$3) ON CONFLICT(workspace_id,team_id) DO NOTHING`, w.ID, valid[0], userID); err != nil {
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}

func (db *Database) RemoveSharedWorkspaceTeam(ctx context.Context, userID, spaceID, workspaceID, teamID string) (*SharedWorkspaceAccess, error) {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		if w.OwnerTeamID != "" && w.OwnerTeamID == teamID {
			return ErrSharedLastOwner
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_teams WHERE workspace_id=$1 AND team_id=$2`, w.ID, teamID); err != nil {
			return err
		}
		if w.AccessScope == SharedAccessScopeRestricted {
			if err := pruneSharedWorkspaceOutsidersTx(ctx, tx, w.ID); err != nil {
				return err
			}
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}

func (db *Database) RemoveSharedWorkspaceMember(ctx context.Context, userID, spaceID, workspaceID, memberUserID string) (*SharedWorkspaceAccess, error) {
	memberUserID = strings.TrimSpace(memberUserID)
	if memberUserID == "" {
		return nil, ErrSpaceInvalid
	}
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		if w.CreatedBy != "" && memberUserID == w.CreatedBy && w.OwnerTeamID == "" {
			return ErrSharedLastOwner
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_workspace_members WHERE workspace_id=$1 AND user_id=$2`, w.ID, memberUserID); err != nil {
			return err
		}
		if w.AccessScope == SharedAccessScopeRestricted {
			if err := pruneSharedWorkspaceOutsidersTx(ctx, tx, w.ID); err != nil {
				return err
			}
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		var err error
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}
