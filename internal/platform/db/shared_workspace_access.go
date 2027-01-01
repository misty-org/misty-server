package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	SharedAccessScopeSpace      = "space"
	SharedAccessScopeRestricted = "restricted"

	SharedInviteKindEmail    = "email"
	SharedInviteKindUsername = "username"
	SharedInviteKindGitHub   = "github_handle"

	maxSharedAccessMembers = 500
	maxSharedAccessTeams   = 100
	maxSharedBatchInvites  = 50
	sharedInviteExpiry     = 7 * 24 * time.Hour
)

var (
	ErrSharedLastOwner = errors.New("a shared workspace keeps its owner")

	sharedUsernamePattern = regexp.MustCompile(`^[a-z0-9_]{3,30}$`)
	sharedEmailPattern    = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	sharedGitHubPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?$`)
)

type SharedAccessMember struct {
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	AddedBy   string    `json:"added_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	IsOwner   bool      `json:"is_owner,omitempty"`
}

type SharedAccessTeam struct {
	TeamID      string    `json:"team_id"`
	Name        string    `json:"name"`
	Key         string    `json:"key"`
	MemberCount int       `json:"member_count"`
	AddedBy     string    `json:"added_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type SharedWorkspaceInvite struct {
	ID              string     `json:"id"`
	SpaceID         string     `json:"space_id"`
	SpaceName       string     `json:"space_name,omitempty"`
	WorkspaceID     string     `json:"workspace_id"`
	WorkspaceName   string     `json:"workspace_name,omitempty"`
	IdentifierKind  string     `json:"identifier_kind"`
	Identifier      string     `json:"identifier"`
	InvitedUserID   string     `json:"invited_user_id,omitempty"`
	InvitedUsername string     `json:"invited_username,omitempty"`
	InvitedByUserID string     `json:"invited_by_user_id"`
	InviterName     string     `json:"inviter_name,omitempty"`
	Status          string     `json:"status"`
	ExpiresAt       time.Time  `json:"expires_at"`
	CreatedAt       time.Time  `json:"created_at"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
}

type SharedWorkspaceAccess struct {
	WorkspaceID string                  `json:"workspace_id"`
	SpaceID     string                  `json:"space_id"`
	AccessScope string                  `json:"access_scope"`
	OwnerUserID string                  `json:"owner_user_id,omitempty"`
	OwnerTeamID string                  `json:"owner_team_id,omitempty"`
	CanManage   bool                    `json:"can_manage"`
	Members     []SharedAccessMember    `json:"members"`
	Teams       []SharedAccessTeam      `json:"teams"`
	Invites     []SharedWorkspaceInvite `json:"invites"`
}

type SharedInviteTarget struct {
	Identifier     string `json:"identifier"`
	IdentifierKind string `json:"identifier_kind,omitempty"`
}

type SharedBatchInviteItem struct {
	Identifier     string                 `json:"identifier"`
	IdentifierKind string                 `json:"identifier_kind"`
	Outcome        string                 `json:"outcome"`
	Member         *SharedAccessMember    `json:"member,omitempty"`
	Invite         *SharedWorkspaceInvite `json:"invite,omitempty"`
	Error          string                 `json:"error,omitempty"`
}

type SharedBatchInviteResult struct {
	Access  *SharedWorkspaceAccess  `json:"access"`
	Results []SharedBatchInviteItem `json:"results"`
}

func validSharedAccessScope(scope string) bool {
	return scope == SharedAccessScopeSpace || scope == SharedAccessScopeRestricted
}

func validGitHubHandle(handle string) bool {
	return sharedGitHubPattern.MatchString(handle) && !strings.Contains(handle, "--")
}

// requireSharedWorkspaceAccessTx checks active Space membership and scoped workspace access.
// Outsiders receive ErrSpaceNotFound so restricted workspaces are never disclosed.
func requireSharedWorkspaceAccessTx(ctx context.Context, tx *sql.Tx, spaceID, workspaceID, userID string) error {
	if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM space_shared_workspaces w
		WHERE w.id=$1 AND w.space_id=$2 AND permit_sees($3,'workspace',w.id)
	)`, workspaceID, spaceID, userID).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrSpaceNotFound
	}
	return nil
}

// canManageSharedWorkspaceTx holds for the workspace creator, an admin of its owning team, or a Space admin.
func canManageSharedWorkspaceTx(ctx context.Context, tx *sql.Tx, w *sharedHeld, userID string) (bool, error) {
	if w.CreatedBy != "" && w.CreatedBy == userID {
		return true, nil
	}
	if w.OwnerTeamID != "" {
		role, err := teamRoleTx(ctx, tx, w.OwnerTeamID, userID)
		if err == nil {
			manages, manageErr := managesTeamTx(ctx, tx, w.OwnerTeamID, userID, role)
			if manageErr != nil {
				return false, manageErr
			}
			if manages {
				return true, nil
			}
		} else if !errors.Is(err, ErrSpaceNotFound) {
			return false, err
		}
	}
	return hasSpacePermissionTx(ctx, tx, userID, w.SpaceID, PermissionSpaceRename)
}

// pruneSharedWorkspaceOutsidersTx removes active participation and skips queued turns for users who lost access.
// A workspace that is only kept from someone's agent is still theirs.
func pruneSharedWorkspaceOutsidersTx(ctx context.Context, tx *sql.Tx, workspaceID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_members m
		WHERE m.workspace_id=$1 AND NOT permit_sees(m.user_id,'workspace',$1) AND NOT misty_run_hides('workspace',$1,m.user_id)`, workspaceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_shared_turns t
		SET state='skipped',reason='left',claimed_until=NULL,finished_at=now()
		WHERE t.workspace_id=$1 AND t.state='queued' AND t.user_id IS NOT NULL
		  AND NOT permit_sees(t.user_id,'workspace',$1) AND NOT misty_run_hides('workspace',$1,t.user_id)`, workspaceID)
	return err
}

func expireSharedWorkspaceInvitesTx(ctx context.Context, tx *sql.Tx, workspaceID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_invites
		SET status='expired',resolved_at=COALESCE(resolved_at,now())
		WHERE ($1='' OR workspace_id=$1) AND status='pending' AND expires_at<=now()`, workspaceID)
	return err
}

func validateSharedTeamListTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, teamIDs []string) ([]string, error) {
	seen := make([]string, 0, len(teamIDs))
	for _, raw := range teamIDs {
		teamID := strings.TrimSpace(raw)
		if teamID == "" || slices.Contains(seen, teamID) {
			continue
		}
		if len(seen) >= maxSharedAccessTeams {
			return nil, ErrSpaceLimit
		}
		if err := teamSpaceTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return nil, err
		}
		if err := requireTeamVisibleTx(ctx, tx, userID, teamID); err != nil {
			return nil, err
		}
		var archived bool
		if err := tx.QueryRowContext(ctx, `SELECT archived_at IS NOT NULL FROM space_teams WHERE id=$1 AND space_id=$2`, teamID, spaceID).Scan(&archived); err != nil {
			return nil, err
		}
		if archived {
			return nil, ErrSpaceInvalid
		}
		seen = append(seen, teamID)
	}
	return seen, nil
}

func sharedWorkspaceAccessTx(ctx context.Context, tx *sql.Tx, w *sharedHeld, userID string) (*SharedWorkspaceAccess, error) {
	if err := expireSharedWorkspaceInvitesTx(ctx, tx, w.ID); err != nil {
		return nil, err
	}
	canManage, err := canManageSharedWorkspaceTx(ctx, tx, w, userID)
	if err != nil {
		return nil, err
	}
	out := &SharedWorkspaceAccess{
		WorkspaceID: w.ID,
		SpaceID:     w.SpaceID,
		AccessScope: w.AccessScope,
		OwnerUserID: w.CreatedBy,
		OwnerTeamID: w.OwnerTeamID,
		CanManage:   canManage,
		Members:     []SharedAccessMember{},
		Teams:       []SharedAccessTeam{},
		Invites:     []SharedWorkspaceInvite{},
	}
	hasOwner := false
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var m SharedAccessMember
		if err := rows.Scan(&m.UserID, &m.Username, &m.AddedBy, &m.CreatedAt); err != nil {
			return err
		}
		m.IsOwner = w.CreatedBy != "" && m.UserID == w.CreatedBy
		if m.IsOwner {
			hasOwner = true
		}
		out.Members = append(out.Members, m)
		return nil
	}, `SELECT wm.user_id,u.username,COALESCE(wm.added_by,''),wm.created_at
		FROM space_shared_workspace_members wm
		JOIN users u ON u.id=wm.user_id
		WHERE wm.workspace_id=$1
		ORDER BY wm.user_id=$2 DESC,wm.created_at,wm.user_id`, w.ID, w.CreatedBy); err != nil {
		return nil, err
	}
	if w.CreatedBy != "" && !hasOwner {
		var owner SharedAccessMember
		err := tx.QueryRowContext(ctx, `SELECT u.id,u.username,w.created_at
			FROM space_shared_workspaces w
			JOIN users u ON u.id=w.created_by
			JOIN space_members sm ON sm.space_id=w.space_id AND sm.user_id=u.id
			WHERE w.id=$1`, w.ID).Scan(&owner.UserID, &owner.Username, &owner.CreatedAt)
		if err == nil {
			owner.IsOwner = true
			out.Members = append([]SharedAccessMember{owner}, out.Members...)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var t SharedAccessTeam
		if err := rows.Scan(&t.TeamID, &t.Name, &t.Key, &t.MemberCount, &t.AddedBy, &t.CreatedAt); err != nil {
			return err
		}
		out.Teams = append(out.Teams, t)
		return nil
	}, `SELECT wt.team_id,t.name,t.key,(SELECT count(*) FROM space_team_members tm WHERE tm.team_id=t.id),
		COALESCE(wt.added_by,''),wt.created_at
		FROM space_shared_workspace_teams wt
		JOIN space_teams t ON t.id=wt.team_id
		WHERE wt.workspace_id=$1 AND (permit_sees($2,'team',t.id) OR $3)
		ORDER BY wt.created_at,t.name,t.id`, w.ID, userID, canManage); err != nil {
		return nil, err
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var inv SharedWorkspaceInvite
		if err := rows.Scan(&inv.ID, &inv.SpaceID, &inv.WorkspaceID, &inv.IdentifierKind, &inv.Identifier,
			&inv.InvitedUserID, &inv.InvitedUsername, &inv.InvitedByUserID, &inv.InviterName,
			&inv.Status, &inv.ExpiresAt, &inv.CreatedAt, &inv.ResolvedAt); err != nil {
			return err
		}
		out.Invites = append(out.Invites, inv)
		return nil
	}, `SELECT i.id,i.space_id,i.workspace_id,i.identifier_kind,i.identifier,
		COALESCE(i.invited_user_id,''),COALESCE(invited.username,''),i.invited_by_user_id,COALESCE(inviter.username,''),
		i.status,i.expires_at,i.created_at,i.resolved_at
		FROM space_shared_workspace_invites i
		LEFT JOIN users invited ON invited.id=i.invited_user_id
		LEFT JOIN users inviter ON inviter.id=i.invited_by_user_id
		WHERE i.workspace_id=$1 AND i.status='pending' AND i.expires_at>now()
		ORDER BY i.created_at DESC,i.id`, w.ID); err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) SharedWorkspaceAccess(ctx context.Context, userID, spaceID, workspaceID string) (*SharedWorkspaceAccess, error) {
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var err error
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}
