package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type OwnerWorkspaceThread struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"server_id"`
	OwnerUserID  string     `json:"owner_user_id"`
	WorkspaceID  string     `json:"workspace_id"`
	Name         string     `json:"name"`
	GitBranch    *string    `json:"git_branch,omitempty"`
	WorktreePath *string    `json:"worktree_path,omitempty"`
	IsDefault    bool       `json:"is_default"`
	StartedBy    *StartedBy `json:"started_by,omitempty"`
	Revision     int64      `json:"revision"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type PutOwnerWorkspaceThreadInput struct {
	ID               string
	Name             string
	GitBranch        *string
	WorktreePath     *string
	IsDefault        *bool
	Archived         *bool
	StartedBy        *StartedBy
	ExpectedRevision int64
}

func scanOwnerWorkspaceThread(scanner interface{ Scan(...any) error }) (*OwnerWorkspaceThread, error) {
	var (
		t            OwnerWorkspaceThread
		gitBranch    sql.NullString
		worktreePath sql.NullString
		archivedAt   sql.NullTime
		startedBy    []byte
	)
	if err := scanner.Scan(
		&t.ID, &t.ServerID, &t.OwnerUserID, &t.WorkspaceID, &t.Name,
		&gitBranch, &worktreePath, &t.IsDefault, &t.Revision, &archivedAt,
		&t.CreatedAt, &t.UpdatedAt, &startedBy,
	); err != nil {
		return nil, err
	}
	if err := readStartedBy(startedBy, &t.StartedBy); err != nil {
		return nil, err
	}
	if gitBranch.Valid && gitBranch.String != "" {
		v := gitBranch.String
		t.GitBranch = &v
	}
	if worktreePath.Valid && worktreePath.String != "" {
		v := worktreePath.String
		t.WorktreePath = &v
	}
	if archivedAt.Valid {
		v := archivedAt.Time
		t.ArchivedAt = &v
	}
	return &t, nil
}

// claimOwnerWorkspaceTx records a workspace for the first person to use its ID, and refuses anyone else.
func claimOwnerWorkspaceTx(ctx context.Context, tx *sql.Tx, serverID, userID, workspaceID string) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO owner_workspaces (id, server_id, owner_user_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (id) DO NOTHING
	`, workspaceID, serverID, userID); err != nil {
		return err
	}
	var owner, server string
	if err := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_workspaces WHERE id = $1`, workspaceID).Scan(&owner, &server); err != nil {
		return err
	}
	if owner != userID || server != serverID {
		return ErrOwnerSyncForbidden
	}
	return nil
}

func ensureDefaultWorkspaceThreadTx(ctx context.Context, tx *sql.Tx, serverID, userID, workspaceID string) (*OwnerWorkspaceThread, error) {
	existing, err := scanOwnerWorkspaceThread(tx.QueryRowContext(ctx, `
		SELECT id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
		FROM owner_workspace_threads
		WHERE workspace_id = $1 AND owner_user_id = $2 AND server_id = $3 AND archived_at IS NULL
		ORDER BY is_default DESC, created_at ASC
		LIMIT 1
	`, workspaceID, userID, serverID))
	if err == nil && existing != nil {
		return existing, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	id := "thr_default_" + workspaceID
	if len(id) > 128 {
		id = "thr_" + uuid.NewString()
	}
	inserted, err := scanOwnerWorkspaceThread(tx.QueryRowContext(ctx, `
		INSERT INTO owner_workspace_threads (id, server_id, owner_user_id, workspace_id, name, is_default, revision)
		VALUES ($1, $2, $3, $4, 'General', true, 1)
		ON CONFLICT DO NOTHING
		RETURNING id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
	`, id, serverID, userID, workspaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return scanOwnerWorkspaceThread(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
			FROM owner_workspace_threads
			WHERE workspace_id = $1 AND owner_user_id = $2 AND server_id = $3
			ORDER BY is_default DESC, created_at ASC
			LIMIT 1
		`, workspaceID, userID, serverID))
	}
	return inserted, err
}

func (db *Database) ListOwnerWorkspaceThreads(ctx context.Context, userID, workspaceID string, includeArchived bool) ([]OwnerWorkspaceThread, error) {
	wsID := strings.TrimSpace(workspaceID)
	if wsID == "" || len(wsID) > 128 {
		return nil, ErrOwnerSyncInvalid
	}
	out := []OwnerWorkspaceThread{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if err := claimOwnerWorkspaceTx(ctx, tx, serverID, userID, wsID); err != nil {
			return err
		}
		if _, err := ensureDefaultWorkspaceThreadTx(ctx, tx, serverID, userID, wsID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
			FROM owner_workspace_threads
			WHERE owner_user_id = $1 AND server_id = $2 AND workspace_id = $3
			  AND ($4 = true OR archived_at IS NULL)
			ORDER BY is_default DESC, created_at ASC, id ASC
		`, userID, serverID, wsID, includeArchived)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t, err := scanOwnerWorkspaceThread(rows)
			if err != nil {
				return err
			}
			out = append(out, *t)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerWorkspaceThread(ctx context.Context, userID, workspaceID string, in PutOwnerWorkspaceThreadInput) (*OwnerWorkspaceThread, error) {
	wsID := strings.TrimSpace(workspaceID)
	name := strings.TrimSpace(in.Name)
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "thr_" + uuid.NewString()
	}
	if wsID == "" || len(wsID) > 128 || len(id) > 128 || name == "" || len(name) > 256 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	startedBy, err := startedByArg(in.StartedBy)
	if err != nil {
		return nil, err
	}
	var branchArg, worktreeArg any
	if in.GitBranch != nil && strings.TrimSpace(*in.GitBranch) != "" {
		branchArg = strings.TrimSpace(*in.GitBranch)
	}
	if in.WorktreePath != nil && strings.TrimSpace(*in.WorktreePath) != "" {
		worktreeArg = strings.TrimSpace(*in.WorktreePath)
	}
	isDefault := false
	if in.IsDefault != nil {
		isDefault = *in.IsDefault
	}
	var out *OwnerWorkspaceThread
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if err := claimOwnerWorkspaceTx(ctx, tx, serverID, userID, wsID); err != nil {
			return err
		}
		var archivedArg any
		if in.Archived != nil && *in.Archived {
			archivedArg = time.Now().UTC()
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_workspace_threads (
					id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, started_by
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $10)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
			`, id, serverID, userID, wsID, name, branchArg, worktreeArg, isDefault, archivedArg, startedBy)
		} else {
			setArchived := in.Archived != nil
			archiveVal := setArchived && *in.Archived
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_workspace_threads
				SET name = $5,
				    git_branch = $6,
				    worktree_path = $7,
				    is_default = CASE WHEN $8 THEN $9 ELSE is_default END,
				    archived_at = CASE
				      WHEN $10 = false THEN archived_at
				      WHEN $11 = true THEN COALESCE(archived_at, now())
				      ELSE NULL
				    END,
				    started_by = COALESCE($13::jsonb, started_by),
				    revision = revision + 1,
				    updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND workspace_id = $4 AND revision = $12
				RETURNING id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
			`, id, userID, serverID, wsID, name, branchArg, worktreeArg, in.IsDefault != nil, isDefault, setArchived, archiveVal, in.ExpectedRevision, startedBy)
		}
		t, scanErr := scanOwnerWorkspaceThread(row)
		if isUniqueViolation(scanErr) {
			return ErrOwnerSyncConflict
		}
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerWorkspaceThread(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, workspace_id, name, git_branch, worktree_path, is_default, revision, archived_at, created_at, updated_at, started_by
				FROM owner_workspace_threads WHERE id = $1
			`, id))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.ServerID != serverID || cur.WorkspaceID != wsID {
				return ErrOwnerSyncForbidden
			}
			out = cur
			return ErrOwnerSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = t
		return nil
	})
	return out, err
}

func (db *Database) DeleteOwnerWorkspaceThread(ctx context.Context, userID, workspaceID, threadID string) error {
	wsID := strings.TrimSpace(workspaceID)
	thrID := strings.TrimSpace(threadID)
	if wsID == "" || thrID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM owner_workspace_threads
			WHERE id = $1 AND workspace_id = $2 AND owner_user_id = $3 AND server_id = $4
		`, thrID, wsID, userID, serverID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrOwnerSyncNotFound
		}
		return nil
	})
}

func (db *Database) DeleteOwnerAgentSession(ctx context.Context, userID, sessionID string) error {
	sessID := strings.TrimSpace(sessionID)
	if sessID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		previousViewers, err := sharedBuildChatViewerIDsTx(ctx, tx, sessID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM owner_agent_sessions
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3
		`, sessID, userID, serverID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrOwnerSyncNotFound
		}
		if len(previousViewers) > 0 {
			if err := notifySharedBuildChatUsersTx(ctx, tx, sessID, previousViewers); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND session_id=$2 AND state<>'taken'`, userID, sessID); err != nil {
			return err
		}
		return forgetChatTx(ctx, tx, userID, sessID)
	})
}
