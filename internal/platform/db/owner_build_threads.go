package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxOwnerBuildThreadsPerUser = 500
	MaxOwnerBuildThreadIDLen    = 128
	MaxOwnerBuildDeviceIDLen    = 160
	MaxOwnerBuildDeviceNameLen  = 128
	MaxOwnerBuildFolderIDLen    = 128
	MaxOwnerBuildFolderNameLen  = 256
	MaxOwnerBuildPathLen        = 1024
	MaxOwnerBuildBranchLen      = 256
	MaxOwnerBuildTitleLen       = 256
	MaxOwnerBuildEngineLen      = 64
	MaxOwnerBuildNoteLen        = 4000
	maxBuildThreadClockSkew     = 5 * time.Minute
)

// AccountTopicBuildThreads announces that the owner's Build thread index changed on one of their devices.
// It carries only the thread ID, never local paths or titles.
const AccountTopicBuildThreads = "build_threads"

var ErrOwnerBuildThreadInvalid = errors.New("invalid owner build thread")

type OwnerBuildThread struct {
	ThreadID       string    `json:"thread_id"`
	HostDeviceID   string    `json:"host_device_id"`
	HostDeviceName string    `json:"host_device_name"`
	FolderID       string    `json:"folder_id"`
	FolderName     string    `json:"folder_name"`
	FolderPath     string    `json:"folder_path"`
	CheckoutPath   string    `json:"checkout_path"`
	WorktreeMode   string    `json:"worktree_mode"`
	WorktreeBranch string    `json:"worktree_branch,omitempty"`
	Title          string    `json:"title"`
	Engine         string    `json:"engine,omitempty"`
	Note           string    `json:"note"`
	Archived       bool      `json:"archived"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type UpsertOwnerBuildThreadInput struct {
	ThreadID       string
	HostDeviceID   string
	HostDeviceName string
	FolderID       string
	FolderName     string
	FolderPath     string
	CheckoutPath   string
	WorktreeMode   string
	WorktreeBranch string
	Title          string
	Engine         string
	// Note is nil when the app doesn't know notes, and then the saved one stays.
	Note      *string
	Archived  bool
	UpdatedAt *time.Time
}

func validBuildWorktreeMode(mode string) bool {
	return mode == "local" || mode == "worktree" || mode == "machine"
}

func scanOwnerBuildThread(scanner interface{ Scan(...any) error }) (*OwnerBuildThread, error) {
	var t OwnerBuildThread
	if err := scanner.Scan(
		&t.ThreadID,
		&t.HostDeviceID,
		&t.HostDeviceName,
		&t.FolderID,
		&t.FolderName,
		&t.FolderPath,
		&t.CheckoutPath,
		&t.WorktreeMode,
		&t.WorktreeBranch,
		&t.Title,
		&t.Engine,
		&t.Note,
		&t.Archived,
		&t.UpdatedAt,
	); err != nil {
		return nil, err
	}
	// Never expose raw local filesystem paths from server storage (SECURITY.md §5).
	t.FolderPath = ""
	t.CheckoutPath = ""
	return &t, nil
}

// ListOwnerBuildThreads returns all synced Build thread index rows for the owner, newest first.
func (db *Database) ListOwnerBuildThreads(ctx context.Context, userID string) ([]OwnerBuildThread, error) {
	out := []OwnerBuildThread{}
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT thread_id, host_device_id, host_device_name, folder_id, folder_name,
			       folder_path, checkout_path, worktree_mode, worktree_branch, title,
			       engine, note, archived, updated_at
			FROM owner_build_threads
			WHERE owner_user_id = $1
			ORDER BY updated_at DESC, thread_id ASC
			LIMIT $2
		`, userID, MaxOwnerBuildThreadsPerUser)
		if err != nil {
			return err
		}
		for rows.Next() {
			t, err := scanOwnerBuildThread(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			out = append(out, *t)
		}
		return cmp.Or(rows.Err(), rows.Close())
	})
	return out, err
}

// UpsertOwnerBuildThread saves or updates one Build thread metadata entry using last-write-wins.
func (db *Database) UpsertOwnerBuildThread(
	ctx context.Context,
	userID string,
	in UpsertOwnerBuildThreadInput,
) (*OwnerBuildThread, error) {
	threadID := strings.TrimSpace(in.ThreadID)
	if threadID == "" || strings.ContainsRune(threadID, '\x00') || utf8.RuneCountInString(threadID) > MaxOwnerBuildThreadIDLen {
		return nil, ErrOwnerBuildThreadInvalid
	}

	mode := strings.TrimSpace(in.WorktreeMode)
	if mode == "" {
		mode = "local"
	}
	if !validBuildWorktreeMode(mode) {
		return nil, ErrOwnerBuildThreadInvalid
	}

	hostDeviceID := sanitizeMeta(in.HostDeviceID, MaxOwnerBuildDeviceIDLen)
	hostDeviceName := sanitizeMeta(in.HostDeviceName, MaxOwnerBuildDeviceNameLen)
	folderID := sanitizeMeta(in.FolderID, MaxOwnerBuildFolderIDLen)
	folderName := sanitizeMeta(in.FolderName, MaxOwnerBuildFolderNameLen)
	// Raw local filesystem paths must never be persisted on the server (SECURITY.md §5).
	folderPath := ""
	checkoutPath := ""
	worktreeBranch := sanitizeMeta(in.WorktreeBranch, MaxOwnerBuildBranchLen)
	title := sanitizeMeta(in.Title, MaxOwnerBuildTitleLen)
	if title == "" {
		title = "New thread"
	}
	engine := sanitizeMeta(in.Engine, MaxOwnerBuildEngineLen)
	var note any
	if in.Note != nil {
		note = sanitizeMeta(*in.Note, MaxOwnerBuildNoteLen)
	}

	now := time.Now().UTC()
	updatedAt := now
	if in.UpdatedAt != nil && !in.UpdatedAt.IsZero() {
		candidate := in.UpdatedAt.UTC()
		if candidate.After(now.Add(maxBuildThreadClockSkew)) {
			updatedAt = now
		} else {
			updatedAt = candidate
		}
	}

	var out *OwnerBuildThread
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			INSERT INTO owner_build_threads (
				owner_user_id, thread_id, host_device_id, host_device_name, folder_id, folder_name,
				folder_path, checkout_path, worktree_mode, worktree_branch, title, engine, archived, updated_at,
				note
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15::text, ''))
			ON CONFLICT (owner_user_id, thread_id) DO UPDATE
			SET host_device_id = COALESCE(NULLIF(EXCLUDED.host_device_id, ''), owner_build_threads.host_device_id),
			    host_device_name = COALESCE(NULLIF(EXCLUDED.host_device_name, ''), owner_build_threads.host_device_name),
			    folder_id = COALESCE(NULLIF(EXCLUDED.folder_id, ''), owner_build_threads.folder_id),
			    folder_name = COALESCE(NULLIF(EXCLUDED.folder_name, ''), owner_build_threads.folder_name),
			    folder_path = '',
			    checkout_path = '',
			    worktree_mode = EXCLUDED.worktree_mode,
			    worktree_branch = EXCLUDED.worktree_branch,
			    title = EXCLUDED.title,
			    engine = COALESCE(NULLIF(EXCLUDED.engine, ''), owner_build_threads.engine),
			    note = COALESCE($15::text, owner_build_threads.note),
			    archived = EXCLUDED.archived,
			    updated_at = EXCLUDED.updated_at
			WHERE EXCLUDED.updated_at >= owner_build_threads.updated_at
			RETURNING thread_id, host_device_id, host_device_name, folder_id, folder_name,
			          folder_path, checkout_path, worktree_mode, worktree_branch, title,
			          engine, note, archived, updated_at
		`, userID, threadID, hostDeviceID, hostDeviceName, folderID, folderName,
			folderPath, checkoutPath, mode, worktreeBranch, title, engine, in.Archived, updatedAt, note)

		saved, scanErr := scanOwnerBuildThread(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			existing, curErr := scanOwnerBuildThread(tx.QueryRowContext(ctx, `
				SELECT thread_id, host_device_id, host_device_name, folder_id, folder_name,
				       folder_path, checkout_path, worktree_mode, worktree_branch, title,
				       engine, note, archived, updated_at
				FROM owner_build_threads
				WHERE owner_user_id = $1 AND thread_id = $2
			`, userID, threadID))
			if curErr != nil {
				return curErr
			}
			out = existing
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		out = saved

		// Keep each account bounded to MaxOwnerBuildThreadsPerUser newest threads.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM owner_build_threads
			WHERE owner_user_id = $1
			  AND thread_id IN (
			      SELECT thread_id
			      FROM owner_build_threads
			      WHERE owner_user_id = $1
			      ORDER BY updated_at DESC, thread_id ASC
			      OFFSET $2
			  )
		`, userID, MaxOwnerBuildThreadsPerUser); err != nil {
			return err
		}

		return notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID,
			Topic:  AccountTopicBuildThreads,
			ID:     threadID,
		})
	})
	if err == nil && out != nil && out.Archived {
		if revokeErr := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
			return revokeSharedBuildChatTx(ctx, tx, userID, threadID)
		}); revokeErr != nil {
			return out, revokeErr
		}
	}
	return out, err
}

// DeleteOwnerBuildThread removes a Build thread index entry for the owner.
func (db *Database) DeleteOwnerBuildThread(ctx context.Context, userID, threadID string) error {
	id := strings.TrimSpace(threadID)
	if id == "" || strings.ContainsRune(id, '\x00') || utf8.RuneCountInString(id) > MaxOwnerBuildThreadIDLen {
		return ErrOwnerBuildThreadInvalid
	}
	if err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM owner_build_threads
			WHERE owner_user_id = $1 AND thread_id = $2
		`, userID, id)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected > 0 {
			return notifyAccountEventTx(ctx, tx, AccountEvent{
				UserID: userID,
				Topic:  AccountTopicBuildThreads,
				ID:     id,
			})
		}
		return nil
	}); err != nil {
		return err
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return revokeSharedBuildChatTx(ctx, tx, userID, id)
	})
}
