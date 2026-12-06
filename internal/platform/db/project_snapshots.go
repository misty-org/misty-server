package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/misty-org/misty-server/internal/projectrepo"
)

const (
	MaxSnapshotHeadBytes = 8192
	MaxSnapshotBodyBytes = 1 << 20
	maxChatSnapshots     = 500
)

var snapshotIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type ChatSnapshot struct {
	ID           string    `json:"id"`
	AuthorUserID string    `json:"author_user_id"`
	Epoch        int64     `json:"epoch"`
	Head         []byte    `json:"head"`
	Body         []byte    `json:"body,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

func (db *Database) ChatSnapshots(ctx context.Context, actorID, projectID string) ([]ChatSnapshot, error) {
	snapshots := []ChatSnapshot{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,author_user_id,epoch,head,created_at FROM project_chat_snapshots
			WHERE project_id=$1 ORDER BY created_at DESC,id LIMIT $2`, projectID, maxChatSnapshots)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var snapshot ChatSnapshot
			if err := rows.Scan(&snapshot.ID, &snapshot.AuthorUserID, &snapshot.Epoch, &snapshot.Head, &snapshot.CreatedAt); err != nil {
				return err
			}
			snapshots = append(snapshots, snapshot)
		}
		return rows.Err()
	})
	return snapshots, err
}

func (db *Database) ChatSnapshot(ctx context.Context, actorID, projectID, snapshotID string) (ChatSnapshot, error) {
	var snapshot ChatSnapshot
	if !snapshotIDPattern.MatchString(snapshotID) {
		return snapshot, ErrProjectNotFound
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT id,author_user_id,epoch,head,body,created_at FROM project_chat_snapshots
			WHERE id=$1 AND project_id=$2`, snapshotID, projectID).
			Scan(&snapshot.ID, &snapshot.AuthorUserID, &snapshot.Epoch, &snapshot.Head, &snapshot.Body, &snapshot.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectNotFound
		}
		return err
	})
	return snapshot, err
}

func (db *Database) AddChatSnapshot(ctx context.Context, actorID, projectID, snapshotID string, head, body []byte) (ChatSnapshot, error) {
	out := ChatSnapshot{ID: snapshotID, AuthorUserID: actorID}
	headEpoch, headSealed := projectrepo.SnapshotEpoch(head)
	bodyEpoch, bodySealed := projectrepo.SnapshotEpoch(body)
	if !snapshotIDPattern.MatchString(snapshotID) || !headSealed || !bodySealed || headEpoch != bodyEpoch ||
		len(head) > MaxSnapshotHeadBytes || len(body) > MaxSnapshotBodyBytes {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, headEpoch); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO project_chat_snapshots(id,project_id,author_user_id,epoch,head,body)
			VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at`, snapshotID, projectID, actorID, int64(headEpoch), head, body).
			Scan(&out.CreatedAt)
		if isUniqueViolation(err) {
			return ErrSpaceConflict
		}
		if err != nil {
			return err
		}
		out.Epoch, out.Head = int64(headEpoch), head
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.snapshot", projectID,
			map[string]any{"project_id": projectID, "id": snapshotID})
		return err
	})
	return out, err
}

func (db *Database) DeleteChatSnapshot(ctx context.Context, actorID, projectID, snapshotID string) error {
	if !snapshotIDPattern.MatchString(snapshotID) {
		return ErrProjectNotFound
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		var author string
		err = tx.QueryRowContext(ctx, `SELECT author_user_id FROM project_chat_snapshots WHERE id=$1 AND project_id=$2 FOR UPDATE`,
			snapshotID, projectID).Scan(&author)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		if author != actorID && member.role != ProjectRoleAdmin {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_chat_snapshots WHERE id=$1`, snapshotID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.snapshot", projectID,
			map[string]any{"project_id": projectID, "id": snapshotID})
		return err
	})
}
