package db

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/projectrepo"
)

const (
	MaxCommentSealedBytes = 16384
	maxBranchComments     = 2000
	maxMirrorURLBytes     = 500
)

type BranchComment struct {
	ID           int64     `json:"id"`
	Branch       string    `json:"branch"`
	ReplyTo      *int64    `json:"reply_to,omitempty"`
	AuthorUserID string    `json:"author_user_id"`
	Epoch        int64     `json:"epoch"`
	Sealed       []byte    `json:"sealed"`
	CreatedAt    time.Time `json:"created_at"`
}

func (db *Database) BranchComments(ctx context.Context, actorID, projectID, branch string) ([]BranchComment, error) {
	comments := []BranchComment{}
	if !projectrepo.ValidBranchName(branch) {
		return comments, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,branch,reply_to,author_user_id,epoch,sealed,created_at
			FROM project_branch_comments WHERE project_id=$1 AND branch=$2 ORDER BY id LIMIT $3`, projectID, branch, maxBranchComments)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var comment BranchComment
			if err := rows.Scan(&comment.ID, &comment.Branch, &comment.ReplyTo, &comment.AuthorUserID, &comment.Epoch, &comment.Sealed, &comment.CreatedAt); err != nil {
				return err
			}
			comments = append(comments, comment)
		}
		return rows.Err()
	})
	return comments, err
}

func (db *Database) AddBranchComment(ctx context.Context, actorID, projectID, branch string, replyTo *int64, sealed []byte) (BranchComment, error) {
	out := BranchComment{Branch: branch, ReplyTo: replyTo, AuthorUserID: actorID}
	epoch, ok := projectrepo.CommentEpoch(sealed)
	if !ok || len(sealed) > MaxCommentSealedBytes || !projectrepo.ValidBranchName(branch) {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		if err := requireWritableEpochTx(ctx, tx, projectID, epoch); err != nil {
			return err
		}
		if replyTo != nil {
			var parentBranch string
			var parentReply sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT branch,reply_to FROM project_branch_comments WHERE id=$1 AND project_id=$2`,
				*replyTo, projectID).Scan(&parentBranch, &parentReply)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (parentBranch != branch || parentReply.Valid)) {
				return ErrSpaceInvalid
			}
			if err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO project_branch_comments(project_id,branch,reply_to,author_user_id,epoch,sealed)
			VALUES($1,$2,$3,$4,$5,$6) RETURNING id,created_at`, projectID, branch, replyTo, actorID, int64(epoch), sealed).
			Scan(&out.ID, &out.CreatedAt); err != nil {
			return err
		}
		out.Epoch, out.Sealed = int64(epoch), sealed
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.comment", projectID,
			map[string]any{"project_id": projectID, "branch": branch, "id": out.ID})
		return err
	})
	return out, err
}

func (db *Database) DeleteBranchComment(ctx context.Context, actorID, projectID string, commentID int64) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		var author, branch string
		err = tx.QueryRowContext(ctx, `SELECT author_user_id,branch FROM project_branch_comments WHERE id=$1 AND project_id=$2 FOR UPDATE`,
			commentID, projectID).Scan(&author, &branch)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		if author != actorID {
			return ErrSpaceForbidden
		}
		var replies int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_branch_comments WHERE reply_to=$1`, commentID).Scan(&replies); err != nil {
			return err
		}
		if replies > 0 {
			return ErrSpaceConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_branch_comments WHERE id=$1`, commentID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.comment", projectID,
			map[string]any{"project_id": projectID, "branch": branch, "id": commentID})
		return err
	})
}

func cleanMirrorURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	if len(raw) > maxMirrorURLBytes || strings.ContainsAny(raw, " \t\r\n\\") {
		return "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") == "" {
		return "", false
	}
	return parsed.String(), true
}

func (db *Database) SetProjectMirror(ctx context.Context, userID, spaceID, projectID, mirrorURL string) (ProjectRules, error) {
	var rules ProjectRules
	clean, ok := cleanMirrorURL(mirrorURL)
	if !ok {
		return rules, ErrSpaceInvalid
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := projectSpaceTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if err := requireProjectAdminTx(ctx, tx, projectID, userID); err != nil {
			return err
		}
		return asServiceTx(ctx, tx, func() error {
			if err := tx.QueryRowContext(ctx, `UPDATE project_rules SET mirror_url=$2,revision=revision+1,updated_at=now()
				WHERE project_id=$1 RETURNING approvals_required,members_may_merge,mirror_url,revision`, projectID, clean).
				Scan(&rules.ApprovalsRequired, &rules.MembersMayMerge, &rules.MirrorURL, &rules.Revision); err != nil {
				return err
			}
			_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "project.rules", projectID, map[string]any{"project_id": projectID})
			return err
		})
	})
	return rules, err
}
