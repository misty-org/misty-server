package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	ProjectRoleAdmin  = "admin"
	ProjectRoleMember = "member"

	maxProjectMembers = 1000
)

var ErrLastProjectAdmin = errors.New("a project keeps at least one admin")

type ProjectMember struct {
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func startProjectTx(ctx context.Context, tx *sql.Tx, spaceID, projectID, userID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_members(project_id,space_id,user_id,role,added_by_user_id)
		VALUES($1,$2,$3,'admin',$3)`, projectID, spaceID, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_key_state(project_id) VALUES($1)`, projectID)
	return err
}

func projectSpaceTx(ctx context.Context, tx *sql.Tx, userID, spaceID, projectID string) error {
	if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_projects WHERE space_id=$1 AND id=$2)`, spaceID, projectID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrSpaceNotFound
	}
	return nil
}

func projectMembersListTx(ctx context.Context, tx *sql.Tx, projectID string) ([]ProjectMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.user_id,pm.role,pm.created_at FROM project_members pm
		JOIN space_members m ON m.space_id=pm.space_id AND m.user_id=pm.user_id
		WHERE pm.project_id=$1 ORDER BY pm.created_at,pm.user_id LIMIT $2`, projectID, maxProjectMembers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []ProjectMember{}
	for rows.Next() {
		var member ProjectMember
		if err := rows.Scan(&member.UserID, &member.Role, &member.CreatedAt); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (db *Database) ProjectMembers(ctx context.Context, userID, spaceID, projectID string) ([]ProjectMember, error) {
	var members []ProjectMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if _, err := projectRoleTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		var err error
		members, err = projectMembersListTx(ctx, tx, projectID)
		return err
	})
	return members, err
}

func (db *Database) AddProjectMember(ctx context.Context, userID, spaceID, projectID, memberID, role string) ([]ProjectMember, error) {
	memberID, role = strings.TrimSpace(memberID), strings.TrimSpace(role)
	if role == "" {
		role = ProjectRoleMember
	}
	if role != ProjectRoleAdmin && role != ProjectRoleMember {
		return nil, ErrSpaceInvalid
	}
	var members []ProjectMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, memberID); err != nil {
			return ErrSpaceInvalid
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members WHERE project_id=$1`, projectID).Scan(&count); err != nil {
			return err
		}
		if count >= maxProjectMembers {
			return ErrSpaceLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO project_members(project_id,space_id,user_id,role,added_by_user_id)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT(project_id,user_id) DO NOTHING`, projectID, spaceID, memberID, role, userID)
		if err != nil {
			return err
		}
		if added, _ := res.RowsAffected(); added == 1 {
			if err := recordProjectMembershipTx(ctx, tx, spaceID, projectID, userID, "project.member_added", memberID); err != nil {
				return err
			}
		}
		members, err = projectMembersListTx(ctx, tx, projectID)
		return err
	})
	return members, err
}

func (db *Database) SetProjectMemberRole(ctx context.Context, userID, spaceID, projectID, memberID, role string) ([]ProjectMember, error) {
	if role != ProjectRoleAdmin && role != ProjectRoleMember {
		return nil, ErrSpaceInvalid
	}
	var members []ProjectMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		if role == ProjectRoleMember {
			if err := keepAnAdminTx(ctx, tx, projectID, memberID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE project_members SET role=$3 WHERE project_id=$1 AND user_id=$2`, projectID, memberID, role)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSpaceNotFound
		}
		if err := recordProjectMembershipTx(ctx, tx, spaceID, projectID, userID, "project.member_role", memberID); err != nil {
			return err
		}
		members, err = projectMembersListTx(ctx, tx, projectID)
		return err
	})
	return members, err
}

func (db *Database) RemoveProjectMember(ctx context.Context, userID, spaceID, projectID, memberID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if memberID != userID {
			if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
				return err
			}
		} else if _, err := projectRoleTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		if err := keepAnAdminTx(ctx, tx, projectID, memberID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM project_members WHERE project_id=$1 AND user_id=$2`, projectID, memberID)
		if err != nil {
			return err
		}
		if removed, _ := res.RowsAffected(); removed != 1 {
			return ErrSpaceNotFound
		}
		if err := markProjectKeyChangeTx(ctx, tx, projectID); err != nil {
			return err
		}
		if err := notifyCollabAccessTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if err := unassignOutsidersTx(ctx, tx, spaceID, projectID, taskActor{userID: userID}); err != nil {
			return err
		}
		return recordProjectMembershipTx(ctx, tx, spaceID, projectID, userID, "project.member_removed", memberID)
	})
}

func keepAnAdminTx(ctx context.Context, tx *sql.Tx, projectID, leavingID string) error {
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members WHERE project_id=$1 AND role='admin' AND user_id<>$2`,
		projectID, leavingID).Scan(&others); err != nil {
		return err
	}
	var leavingIsAdmin bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_members WHERE project_id=$1 AND user_id=$2 AND role='admin')`,
		projectID, leavingID).Scan(&leavingIsAdmin); err != nil {
		return err
	}
	if leavingIsAdmin && others == 0 {
		return ErrLastProjectAdmin
	}
	return nil
}

func markProjectKeyChangeTx(ctx context.Context, tx *sql.Tx, projectID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_key_state(project_id,min_epoch,rotation_pending)
		VALUES($1,1,true)
		ON CONFLICT(project_id) DO UPDATE SET min_epoch=project_key_state.epoch+1,rotation_pending=true,updated_at=now()`, projectID)
	return err
}

func recordProjectMembershipTx(ctx context.Context, tx *sql.Tx, spaceID, projectID, actorID, kind, memberID string) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, kind, projectID, map[string]any{"project_id": projectID, "user_id": memberID})
	return err
}
