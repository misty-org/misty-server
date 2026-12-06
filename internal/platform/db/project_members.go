package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	ProjectRoleAdmin  = "admin"
	ProjectRoleMember = "member"

	maxProjectMembers = 1000
)

var (
	ErrDefaultProjectProtected = errors.New("the default project can't be removed")
	ErrLastProjectAdmin        = errors.New("a project keeps at least one admin")
)

type ProjectMember struct {
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

type ProjectRules struct {
	ApprovalsRequired int    `json:"approvals_required"`
	MembersMayMerge   bool   `json:"members_may_merge"`
	MirrorURL         string `json:"mirror_url"`
	Revision          int64  `json:"revision"`
}

func startProjectTx(ctx context.Context, tx *sql.Tx, spaceID, projectID, userID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_members(project_id,space_id,user_id,role,added_by_user_id)
		VALUES($1,$2,$3,'admin',$3)`, projectID, spaceID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_rules(project_id) VALUES($1)`, projectID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_key_state(project_id) VALUES($1)`, projectID)
	return err
}

const (
	DefaultProjectName = "Personal"
	DefaultProjectKey  = "ME"
)

func createDefaultProjectTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	id := "space_project_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_projects(id,space_id,name,key,description,position,created_by_user_id,is_default)
		VALUES($1,$2,$3,$4,'',0,$5,true)`, id, spaceID, DefaultProjectName, DefaultProjectKey, userID); err != nil {
		return err
	}
	return startProjectTx(ctx, tx, spaceID, id, userID)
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

func (db *Database) ProjectRules(ctx context.Context, userID, spaceID, projectID string) (ProjectRules, error) {
	var rules ProjectRules
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if _, err := projectRoleTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		return asServiceTx(ctx, tx, func() error {
			return tx.QueryRowContext(ctx, `SELECT approvals_required,members_may_merge,mirror_url,revision FROM project_rules WHERE project_id=$1`,
				projectID).Scan(&rules.ApprovalsRequired, &rules.MembersMayMerge, &rules.MirrorURL, &rules.Revision)
		})
	})
	return rules, err
}

func (db *Database) SetProjectRules(ctx context.Context, userID, spaceID, projectID string, input ProjectRules) (ProjectRules, error) {
	if input.ApprovalsRequired < 0 || input.ApprovalsRequired > 10 {
		return input, ErrSpaceInvalid
	}
	var rules ProjectRules
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		return asServiceTx(ctx, tx, func() error {
			err := tx.QueryRowContext(ctx, `UPDATE project_rules SET approvals_required=$2,members_may_merge=$3,revision=revision+1,updated_at=now()
				WHERE project_id=$1 AND ($4=0 OR revision=$4) RETURNING approvals_required,members_may_merge,mirror_url,revision`,
				projectID, input.ApprovalsRequired, input.MembersMayMerge, input.Revision).Scan(&rules.ApprovalsRequired, &rules.MembersMayMerge, &rules.MirrorURL, &rules.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceConflict
			}
			if err != nil {
				return err
			}
			_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.rules", projectID, map[string]any{"project_id": projectID})
			return err
		})
	})
	return rules, err
}
