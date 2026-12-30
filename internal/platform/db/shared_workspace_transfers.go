package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

const SharedTransferExpiry = 7 * 24 * time.Hour

var (
	ErrSharedTransferNotFound = errors.New("transfer request not found")
	ErrSharedTransferPending  = errors.New("a transfer request is already pending for this workspace")
	ErrSharedTransferExpired  = errors.New("transfer request expired")
)

type SharedWorkspaceTransfer struct {
	ID            string     `json:"id"`
	SpaceID       string     `json:"space_id"`
	WorkspaceID   string     `json:"workspace_id"`
	WorkspaceName string     `json:"workspace_name,omitempty"`
	FromUserID    string     `json:"from_user_id"`
	FromUsername  string     `json:"from_username,omitempty"`
	ToUserID      string     `json:"to_user_id,omitempty"`
	ToUsername    string     `json:"to_username,omitempty"`
	ToTeamID      string     `json:"to_team_id,omitempty"`
	ToTeamName    string     `json:"to_team_name,omitempty"`
	Message       string     `json:"message"`
	Status        string     `json:"status"`
	ExpiresAt     time.Time  `json:"expires_at"`
	CreatedAt     time.Time  `json:"created_at"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
	CanAccept     bool       `json:"can_accept,omitempty"`
	CanCancel     bool       `json:"can_cancel,omitempty"`
}

type NewSharedTransfer struct {
	ToUserID string `json:"to_user_id,omitempty"`
	ToTeamID string `json:"to_team_id,omitempty"`
	Message  string `json:"message,omitempty"`
}

const sharedTransferSelectSQL = `SELECT tr.id,tr.space_id,tr.workspace_id,w.name,
	tr.from_user_id,COALESCE(fu.username,''),
	COALESCE(tr.to_user_id,''),COALESCE(tu.username,''),
	COALESCE(tr.to_team_id,''),COALESCE(tt.name,''),
	tr.message,tr.status,tr.expires_at,tr.created_at,tr.resolved_at
	FROM space_shared_workspace_transfers tr
	JOIN space_shared_workspaces w ON w.id=tr.workspace_id
	LEFT JOIN users fu ON fu.id=tr.from_user_id
	LEFT JOIN users tu ON tu.id=tr.to_user_id
	LEFT JOIN space_teams tt ON tt.id=tr.to_team_id`

func scanSharedTransfer(row interface{ Scan(...any) error }) (SharedWorkspaceTransfer, error) {
	var out SharedWorkspaceTransfer
	err := row.Scan(&out.ID, &out.SpaceID, &out.WorkspaceID, &out.WorkspaceName,
		&out.FromUserID, &out.FromUsername, &out.ToUserID, &out.ToUsername,
		&out.ToTeamID, &out.ToTeamName, &out.Message, &out.Status,
		&out.ExpiresAt, &out.CreatedAt, &out.ResolvedAt)
	return out, err
}

func expireSharedTransfersTx(ctx context.Context, tx *sql.Tx, spaceID, workspaceID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_transfers
		SET status='expired',resolved_at=COALESCE(resolved_at,now())
		WHERE space_id=$1 AND ($2='' OR workspace_id=$2) AND status='pending' AND expires_at<=now()`,
		spaceID, workspaceID)
	return err
}

func canAcceptSharedTransferTx(ctx context.Context, tx *sql.Tx, tr SharedWorkspaceTransfer, userID string) (bool, error) {
	if tr.Status != "pending" || time.Now().After(tr.ExpiresAt) {
		return false, nil
	}
	if tr.ToUserID != "" {
		return tr.ToUserID == userID, nil
	}
	if tr.ToTeamID != "" {
		role, err := teamRoleTx(ctx, tx, tr.ToTeamID, userID)
		if errors.Is(err, ErrSpaceNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return managesTeamTx(ctx, tx, tr.ToTeamID, userID, role)
	}
	return false, nil
}

func populateTransferPermissionsTx(ctx context.Context, tx *sql.Tx, tr *SharedWorkspaceTransfer, userID string) error {
	if tr.Status != "pending" || time.Now().After(tr.ExpiresAt) {
		tr.CanAccept = false
		tr.CanCancel = false
		return nil
	}
	var err error
	tr.CanAccept, err = canAcceptSharedTransferTx(ctx, tx, *tr, userID)
	if err != nil {
		return err
	}
	if tr.FromUserID == userID {
		tr.CanCancel = true
		return nil
	}
	held := &sharedHeld{ID: tr.WorkspaceID, SpaceID: tr.SpaceID}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by,''),access_scope,COALESCE(owner_team_id,'')
		FROM space_shared_workspaces WHERE id=$1 AND space_id=$2`, tr.WorkspaceID, tr.SpaceID).
		Scan(&held.CreatedBy, &held.AccessScope, &held.OwnerTeamID)
	if errors.Is(err, sql.ErrNoRows) {
		tr.CanCancel = false
		return nil
	}
	if err != nil {
		return err
	}
	tr.CanCancel, err = canManageSharedWorkspaceTx(ctx, tx, held, userID)
	return err
}

func sharedTransferByIDTx(ctx context.Context, tx *sql.Tx, spaceID, transferID string) (*SharedWorkspaceTransfer, error) {
	tr, err := scanSharedTransfer(tx.QueryRowContext(ctx, sharedTransferSelectSQL+` WHERE tr.id=$1 AND tr.space_id=$2`, transferID, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSharedTransferNotFound
	}
	return &tr, err
}

// CreateSharedWorkspaceTransfer initiates an ownership handoff to another Space member or Space team with a 7-day acceptance window.
func (db *Database) CreateSharedWorkspaceTransfer(
	ctx context.Context,
	userID, spaceID, workspaceID string,
	in NewSharedTransfer,
) (*SharedWorkspaceTransfer, error) {
	toUser := strings.TrimSpace(in.ToUserID)
	toTeam := strings.TrimSpace(in.ToTeamID)
	if (toUser == "") == (toTeam == "") {
		return nil, ErrSpaceInvalid
	}
	message := strings.TrimSpace(in.Message)
	if utf8.RuneCountInString(message) > 500 || strings.ContainsRune(message, 0) {
		return nil, ErrSpaceInvalid
	}
	if message != "" && !wordfilter.Allows(message) {
		return nil, ErrContentNotAllowed
	}

	var out *SharedWorkspaceTransfer
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if w.Archived {
			return ErrSpaceInvalid
		}
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := expireSharedTransfersTx(ctx, tx, spaceID, w.ID); err != nil {
			return err
		}
		pending, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_workspace_transfers WHERE workspace_id=$1 AND status='pending'`, w.ID)
		if err != nil {
			return err
		}
		if pending > 0 {
			return ErrSharedTransferPending
		}

		if toUser != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, toUser); err != nil {
				return ErrSpaceInvalid
			}
			if w.CreatedBy == toUser && w.OwnerTeamID == "" {
				return ErrSpaceInvalid
			}
			blocked, err := blockedEitherWayTx(ctx, tx, userID, toUser)
			if err != nil {
				return err
			}
			if blocked {
				return ErrSpaceForbidden
			}
		} else {
			if w.OwnerTeamID == toTeam {
				return ErrSpaceInvalid
			}
			valid, err := validateSharedTeamListTx(ctx, tx, userID, spaceID, []string{toTeam})
			if err != nil {
				return err
			}
			if len(valid) == 0 {
				return ErrSpaceInvalid
			}
		}

		id := "swt_" + uuid.NewString()
		expiresAt := time.Now().UTC().Add(SharedTransferExpiry)
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_transfers
			(id,space_id,workspace_id,from_user_id,to_user_id,to_team_id,message,status,expires_at)
			VALUES($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),$7,'pending',$8)`,
			id, spaceID, w.ID, userID, toUser, toTeam, message, expiresAt); err != nil {
			if isUniqueViolation(err) {
				return ErrSharedTransferPending
			}
			return err
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedTransferByIDTx(ctx, tx, spaceID, id)
		if err != nil {
			return err
		}
		return populateTransferPermissionsTx(ctx, tx, out, userID)
	})
	return out, err
}

// ListSharedWorkspaceTransfers lists incoming and outgoing transfers for one workspace or across a Space.
func (db *Database) ListSharedWorkspaceTransfers(
	ctx context.Context,
	userID, spaceID, workspaceID string,
) ([]SharedWorkspaceTransfer, error) {
	items := []SharedWorkspaceTransfer{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := sharedMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := expireSharedTransfersTx(ctx, tx, spaceID, workspaceID); err != nil {
			return err
		}
		if workspaceID != "" {
			var canSee bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM space_shared_workspaces w
				WHERE w.id=$1 AND w.space_id=$2 AND (
					misty_sees_shared_workspace(w.id,$3)
					OR EXISTS(SELECT 1 FROM space_shared_workspace_transfers tr
						WHERE tr.workspace_id=w.id AND (
							tr.from_user_id=$3
							OR tr.to_user_id=$3
							OR (tr.to_team_id IS NOT NULL AND EXISTS(
								SELECT 1 FROM space_team_members tm WHERE tm.team_id=tr.to_team_id AND tm.user_id=$3 AND tm.role='admin'
							))
						))
				)
			)`, workspaceID, spaceID, userID).Scan(&canSee)
			if err != nil {
				return err
			}
			if !canSee {
				return ErrSpaceNotFound
			}
		}

		isSpaceAdmin, err := hasSpacePermissionTx(ctx, tx, userID, spaceID, PermissionSpaceRename)
		if err != nil {
			return err
		}
		query := sharedTransferSelectSQL + ` WHERE tr.space_id=$1`
		args := []any{spaceID}
		if workspaceID != "" {
			query += ` AND tr.workspace_id=$2 ORDER BY tr.created_at DESC,tr.id LIMIT 50`
			args = append(args, workspaceID)
		} else {
			query += ` AND (
				tr.from_user_id=$2
				OR tr.to_user_id=$2
				OR w.created_by=$2
				OR $3
				OR (tr.to_team_id IS NOT NULL AND EXISTS(
					SELECT 1 FROM space_team_members tm WHERE tm.team_id=tr.to_team_id AND tm.user_id=$2 AND tm.role='admin'
				))
				OR (w.owner_team_id IS NOT NULL AND EXISTS(
					SELECT 1 FROM space_team_members tm WHERE tm.team_id=w.owner_team_id AND tm.user_id=$2 AND tm.role='admin'
				))
			) ORDER BY tr.status='pending' DESC,tr.created_at DESC,tr.id LIMIT 100`
			args = append(args, userID, isSpaceAdmin)
		}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			item, err := scanSharedTransfer(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
			return nil
		}, query, args...); err != nil {
			return err
		}
		for i := range items {
			if err := populateTransferPermissionsTx(ctx, tx, &items[i], userID); err != nil {
				return err
			}
		}
		return nil
	})
	return items, err
}
