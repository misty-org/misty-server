package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type parsedSharedTarget struct {
	kind       string
	identifier string
	ambiguous  bool
}

func parseSharedInviteTarget(target SharedInviteTarget) (parsedSharedTarget, error) {
	raw := strings.TrimSpace(target.Identifier)
	if raw == "" || len(raw) > 320 || strings.ContainsRune(raw, 0) {
		return parsedSharedTarget{}, ErrSpaceInvalid
	}
	kind := strings.ToLower(strings.TrimSpace(target.IdentifierKind))
	lower := strings.ToLower(raw)

	switch kind {
	case SharedInviteKindEmail:
		email := normalizeEmail(raw)
		if !sharedEmailPattern.MatchString(email) {
			return parsedSharedTarget{}, ErrSpaceInvalid
		}
		return parsedSharedTarget{kind: SharedInviteKindEmail, identifier: email}, nil
	case SharedInviteKindUsername:
		name := strings.TrimPrefix(lower, "@")
		if !sharedUsernamePattern.MatchString(name) {
			return parsedSharedTarget{}, ErrSpaceInvalid
		}
		return parsedSharedTarget{kind: SharedInviteKindUsername, identifier: name}, nil
	case SharedInviteKindGitHub:
		handle := strings.TrimPrefix(strings.TrimPrefix(lower, "github:"), "@")
		if !validGitHubHandle(handle) {
			return parsedSharedTarget{}, ErrSpaceInvalid
		}
		return parsedSharedTarget{kind: SharedInviteKindGitHub, identifier: handle}, nil
	case "":
		if strings.HasPrefix(lower, "github:") {
			handle := strings.TrimPrefix(strings.TrimPrefix(lower, "github:"), "@")
			if !validGitHubHandle(handle) {
				return parsedSharedTarget{}, ErrSpaceInvalid
			}
			return parsedSharedTarget{kind: SharedInviteKindGitHub, identifier: handle}, nil
		}
		if !strings.HasPrefix(raw, "@") && strings.Contains(raw, "@") {
			email := normalizeEmail(raw)
			if !sharedEmailPattern.MatchString(email) {
				return parsedSharedTarget{}, ErrSpaceInvalid
			}
			return parsedSharedTarget{kind: SharedInviteKindEmail, identifier: email}, nil
		}
		if strings.HasPrefix(raw, "@") {
			handle := strings.TrimPrefix(lower, "@")
			if strings.Contains(handle, "-") {
				if !validGitHubHandle(handle) {
					return parsedSharedTarget{}, ErrSpaceInvalid
				}
				return parsedSharedTarget{kind: SharedInviteKindGitHub, identifier: handle}, nil
			}
			if sharedUsernamePattern.MatchString(handle) {
				return parsedSharedTarget{kind: SharedInviteKindUsername, identifier: handle, ambiguous: validGitHubHandle(handle)}, nil
			}
			if validGitHubHandle(handle) {
				return parsedSharedTarget{kind: SharedInviteKindGitHub, identifier: handle}, nil
			}
			return parsedSharedTarget{}, ErrSpaceInvalid
		}
		if sharedUsernamePattern.MatchString(lower) {
			return parsedSharedTarget{kind: SharedInviteKindUsername, identifier: lower}, nil
		}
		return parsedSharedTarget{}, ErrSpaceInvalid
	default:
		return parsedSharedTarget{}, ErrSpaceInvalid
	}
}

func (db *Database) BatchInviteSharedWorkspace(
	ctx context.Context,
	userID, spaceID, workspaceID string,
	targets []SharedInviteTarget,
) (*SharedBatchInviteResult, error) {
	if len(targets) == 0 || len(targets) > maxSharedBatchInvites {
		return nil, ErrSpaceInvalid
	}
	out := &SharedBatchInviteResult{Results: make([]SharedBatchInviteItem, 0, len(targets))}
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := expireSharedWorkspaceInvitesTx(ctx, tx, w.ID); err != nil {
			return err
		}
		canInviteOutside, err := hasSpacePermissionTx(ctx, tx, userID, spaceID, PermissionSpaceInvite)
		if err != nil {
			return err
		}
		var inviterName string
		if err := tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1`, userID).Scan(&inviterName); err != nil {
			return err
		}
		seen := map[string]bool{}
		changed := false

		for _, rawTarget := range targets {
			parsed, parseErr := parseSharedInviteTarget(rawTarget)
			if parseErr != nil {
				out.Results = append(out.Results, SharedBatchInviteItem{
					Identifier:     strings.TrimSpace(rawTarget.Identifier),
					IdentifierKind: strings.TrimSpace(rawTarget.IdentifierKind),
					Outcome:        "error",
					Error:          "Enter a valid email, username, or GitHub handle.",
				})
				continue
			}

			var resolvedID, resolvedUsername string
			switch parsed.kind {
			case SharedInviteKindEmail:
				err := tx.QueryRowContext(ctx, `SELECT id,username FROM users WHERE lower(email)=$1 AND lifecycle_state='active'`, parsed.identifier).
					Scan(&resolvedID, &resolvedUsername)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			case SharedInviteKindUsername:
				err := tx.QueryRowContext(ctx, `SELECT id,username FROM users WHERE lower(username)=$1 AND lifecycle_state='active'`, parsed.identifier).
					Scan(&resolvedID, &resolvedUsername)
				if errors.Is(err, sql.ErrNoRows) && parsed.ambiguous {
					// Treat an @handle with no matching Misty username as a GitHub handle invite.
					parsed.kind = SharedInviteKindGitHub
				} else if errors.Is(err, sql.ErrNoRows) {
					out.Results = append(out.Results, SharedBatchInviteItem{
						Identifier:     parsed.identifier,
						IdentifierKind: parsed.kind,
						Outcome:        "error",
						Error:          "No Misty account found for that username.",
					})
					continue
				} else if err != nil {
					return err
				}
			}

			dedupeKey := parsed.kind + ":" + strings.ToLower(parsed.identifier)
			if seen[dedupeKey] {
				continue
			}
			seen[dedupeKey] = true

			if resolvedID != "" {
				blocked, err := blockedEitherWayTx(ctx, tx, userID, resolvedID)
				if err != nil {
					return err
				}
				if blocked {
					out.Results = append(out.Results, SharedBatchInviteItem{
						Identifier:     parsed.identifier,
						IdentifierKind: parsed.kind,
						Outcome:        "error",
						Error:          "This person cannot be invited.",
					})
					continue
				}
				var inSpace bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, resolvedID).Scan(&inSpace); err != nil {
					return err
				}
				if inSpace {
					if resolvedID == w.CreatedBy {
						out.Results = append(out.Results, SharedBatchInviteItem{
							Identifier:     parsed.identifier,
							IdentifierKind: parsed.kind,
							Outcome:        "already_member",
						})
						continue
					}
					var exists bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_shared_workspace_members WHERE workspace_id=$1 AND user_id=$2)`, w.ID, resolvedID).Scan(&exists); err != nil {
						return err
					}
					if exists {
						out.Results = append(out.Results, SharedBatchInviteItem{
							Identifier:     parsed.identifier,
							IdentifierKind: parsed.kind,
							Outcome:        "already_member",
						})
						continue
					}
					memberCount, err := countedTx(ctx, tx, `SELECT count(*) FROM space_shared_workspace_members WHERE workspace_id=$1`, w.ID)
					if err != nil {
						return err
					}
					if memberCount >= maxSharedAccessMembers {
						return ErrSpaceLimit
					}
					member := &SharedAccessMember{UserID: resolvedID, Username: resolvedUsername, AddedBy: userID}
					if err := tx.QueryRowContext(ctx, `INSERT INTO space_shared_workspace_members(workspace_id,space_id,user_id,added_by)
						VALUES($1,$2,$3,$4) RETURNING created_at`, w.ID, spaceID, resolvedID, userID).Scan(&member.CreatedAt); err != nil {
						return err
					}
					changed = true
					out.Results = append(out.Results, SharedBatchInviteItem{
						Identifier:     parsed.identifier,
						IdentifierKind: parsed.kind,
						Outcome:        "added",
						Member:         member,
					})
					continue
				}
			}

			if !canInviteOutside {
				out.Results = append(out.Results, SharedBatchInviteItem{
					Identifier:     parsed.identifier,
					IdentifierKind: parsed.kind,
					Outcome:        "error",
					Error:          "You need Space invite permission to invite people outside this Space.",
				})
				continue
			}

			var existing SharedWorkspaceInvite
			err := tx.QueryRowContext(ctx, `SELECT id,space_id,workspace_id,identifier_kind,identifier,COALESCE(invited_user_id,''),
				invited_by_user_id,status,expires_at,created_at
				FROM space_shared_workspace_invites
				WHERE workspace_id=$1 AND identifier_kind=$2 AND lower(identifier)=lower($3)
				  AND status='pending' AND expires_at>now()`, w.ID, parsed.kind, parsed.identifier).
				Scan(&existing.ID, &existing.SpaceID, &existing.WorkspaceID, &existing.IdentifierKind, &existing.Identifier,
					&existing.InvitedUserID, &existing.InvitedByUserID, &existing.Status, &existing.ExpiresAt, &existing.CreatedAt)
			if err == nil {
				existing.InvitedUsername = resolvedUsername
				existing.InviterName = inviterName
				out.Results = append(out.Results, SharedBatchInviteItem{
					Identifier:     parsed.identifier,
					IdentifierKind: parsed.kind,
					Outcome:        "already_invited",
					Invite:         &existing,
				})
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}

			invite := &SharedWorkspaceInvite{
				ID:              "swi_" + uuid.NewString(),
				SpaceID:         spaceID,
				WorkspaceID:     w.ID,
				IdentifierKind:  parsed.kind,
				Identifier:      parsed.identifier,
				InvitedUserID:   resolvedID,
				InvitedUsername: resolvedUsername,
				InvitedByUserID: userID,
				InviterName:     inviterName,
				Status:          "pending",
				ExpiresAt:       time.Now().UTC().Add(sharedInviteExpiry),
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO space_shared_workspace_invites
				(id,space_id,workspace_id,identifier_kind,identifier,invited_user_id,invited_by_user_id,status,expires_at)
				VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,'pending',$8) RETURNING created_at`,
				invite.ID, spaceID, w.ID, invite.IdentifierKind, invite.Identifier, resolvedID, userID, invite.ExpiresAt).
				Scan(&invite.CreatedAt); err != nil {
				return err
			}
			if resolvedID != "" {
				if err := notifyInviteeTx(ctx, tx, spaceID, resolvedID); err != nil {
					return err
				}
			}
			changed = true
			out.Results = append(out.Results, SharedBatchInviteItem{
				Identifier:     parsed.identifier,
				IdentifierKind: parsed.kind,
				Outcome:        "invited",
				Invite:         invite,
			})
		}

		if changed {
			if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
				return err
			}
		}
		out.Access, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}
