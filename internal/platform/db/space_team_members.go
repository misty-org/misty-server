package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	TeamRoleAdmin  = "admin"
	TeamRoleMember = "member"

	maxTeamMembers = 1000
)

var ErrLastTeamAdmin = errors.New("a team keeps at least one admin")

type TeamMember struct {
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func startTeamTx(ctx context.Context, tx *sql.Tx, spaceID, teamID, userID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_team_members(team_id,space_id,user_id,role,added_by_user_id)
		VALUES($1,$2,$3,'admin',$3)`, teamID, spaceID, userID); err != nil {
		return err
	}
	return nil
}

func teamSpaceTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID string) error {
	if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_teams WHERE space_id=$1 AND id=$2)`, spaceID, teamID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrSpaceNotFound
	}
	return nil
}

// namedTeamTx says whether a list may be asked of one team. No name means every team that the person sees.
func namedTeamTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID string) error {
	if teamID == "" {
		return nil
	}
	if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
		return err
	}
	return requireTeamVisibleTx(ctx, tx, userID, teamID)
}

func teamMembersListTx(ctx context.Context, tx *sql.Tx, teamID string) ([]TeamMember, error) {
	rows, err := tx.QueryContext(ctx, `SELECT tm.user_id,tm.role,tm.created_at FROM space_team_members tm
		JOIN space_members m ON m.space_id=tm.space_id AND m.user_id=tm.user_id
		WHERE tm.team_id=$1 ORDER BY tm.created_at,tm.user_id LIMIT $2`, teamID, maxTeamMembers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []TeamMember{}
	for rows.Next() {
		var member TeamMember
		if err := rows.Scan(&member.UserID, &member.Role, &member.CreatedAt); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (db *Database) TeamMembers(ctx context.Context, userID, spaceID, teamID string) ([]TeamMember, error) {
	var members []TeamMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		if _, err := teamRoleTx(ctx, tx, teamID, userID); err != nil {
			return err
		}
		var err error
		members, err = teamMembersListTx(ctx, tx, teamID)
		return err
	})
	return members, err
}

func (db *Database) AddTeamMember(ctx context.Context, userID, spaceID, teamID, memberID, role string) ([]TeamMember, error) {
	memberID, role = strings.TrimSpace(memberID), strings.TrimSpace(role)
	if role == "" {
		role = TeamRoleMember
	}
	if role != TeamRoleAdmin && role != TeamRoleMember {
		return nil, ErrSpaceInvalid
	}
	var members []TeamMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		private := true
		if err := tx.QueryRowContext(ctx, `SELECT private FROM space_teams WHERE id=$1`, teamID).Scan(&private); err != nil {
			return err
		}
		// Anyone may join an open team. The rest is up to its admins.
		if joining := memberID == userID && role == TeamRoleMember && !private; !joining {
			if err := requireTeamAdminTx(ctx, tx, teamID, userID); err != nil {
				return err
			}
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, memberID); err != nil {
			return ErrSpaceInvalid
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_team_members WHERE team_id=$1`, teamID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTeamMembers {
			return ErrSpaceLimit
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO space_team_members(team_id,space_id,user_id,role,added_by_user_id)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT(team_id,user_id) DO NOTHING`, teamID, spaceID, memberID, role, userID)
		if err != nil {
			return err
		}
		if added, _ := res.RowsAffected(); added == 1 {
			if err := recordTeamMembershipTx(ctx, tx, spaceID, teamID, userID, "team.member_added", memberID); err != nil {
				return err
			}
		}
		members, err = teamMembersListTx(ctx, tx, teamID)
		return err
	})
	return members, err
}

func (db *Database) SetTeamMemberRole(ctx context.Context, userID, spaceID, teamID, memberID, role string) ([]TeamMember, error) {
	if role != TeamRoleAdmin && role != TeamRoleMember {
		return nil, ErrSpaceInvalid
	}
	var members []TeamMember
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		if err := requireTeamAdminTx(ctx, tx, teamID, userID); err != nil {
			return err
		}
		if role == TeamRoleMember {
			if err := keepAnAdminTx(ctx, tx, teamID, memberID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_team_members SET role=$3 WHERE team_id=$1 AND user_id=$2`, teamID, memberID, role)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSpaceNotFound
		}
		if err := recordTeamMembershipTx(ctx, tx, spaceID, teamID, userID, "team.member_role", memberID); err != nil {
			return err
		}
		members, err = teamMembersListTx(ctx, tx, teamID)
		return err
	})
	return members, err
}

func (db *Database) RemoveTeamMember(ctx context.Context, userID, spaceID, teamID, memberID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		if memberID != userID {
			if err := requireTeamAdminTx(ctx, tx, teamID, userID); err != nil {
				return err
			}
		} else if _, err := teamRoleTx(ctx, tx, teamID, userID); err != nil {
			return err
		}
		if err := keepAnAdminTx(ctx, tx, teamID, memberID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_team_members WHERE team_id=$1 AND user_id=$2`, teamID, memberID)
		if err != nil {
			return err
		}
		if removed, _ := res.RowsAffected(); removed != 1 {
			return ErrSpaceNotFound
		}
		if err := notifyCollabAccessTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if err := unassignOutsidersTx(ctx, tx, spaceID, teamID, userID); err != nil {
			return err
		}
		return recordTeamMembershipTx(ctx, tx, spaceID, teamID, userID, "team.member_removed", memberID)
	})
}

func keepAnAdminTx(ctx context.Context, tx *sql.Tx, teamID, leavingID string) error {
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_team_members WHERE team_id=$1 AND role='admin' AND user_id<>$2`,
		teamID, leavingID).Scan(&others); err != nil {
		return err
	}
	var leavingIsAdmin bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_team_members WHERE team_id=$1 AND user_id=$2 AND role='admin')`,
		teamID, leavingID).Scan(&leavingIsAdmin); err != nil {
		return err
	}
	if leavingIsAdmin && others == 0 {
		return ErrLastTeamAdmin
	}
	return nil
}

func recordTeamMembershipTx(ctx context.Context, tx *sql.Tx, spaceID, teamID, actorID, kind, memberID string) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, kind, teamID, map[string]any{"team_id": teamID, "user_id": memberID})
	return err
}
