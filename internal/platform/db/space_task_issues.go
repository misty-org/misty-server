package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

type SpaceTaskIssue struct {
	TaskID              string    `json:"task_id"`
	Repo                string    `json:"repo"`
	Number              int       `json:"number"`
	URL                 string    `json:"url"`
	SyncedTitle         string    `json:"synced_title"`
	SyncedBodyHash      string    `json:"synced_body_hash"`
	SyncedOpen          bool      `json:"synced_open"`
	SyncedLabels        []string  `json:"synced_labels"`
	CopiedIssueComments []string  `json:"copied_issue_comments"`
	CopiedTaskComments  []string  `json:"copied_task_comments"`
	UpdatedAt           time.Time `json:"updated_at"`
}

const maxIssueLinks = 500

func (db *Database) SpaceTaskIssues(ctx context.Context, userID, spaceID, projectID string) ([]SpaceTaskIssue, error) {
	out := []SpaceTaskIssue{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT task_id,repo,number,url,synced_title,synced_body_hash,synced_open,synced_labels,
			copied_issue_comments,copied_task_comments,updated_at FROM space_task_issues WHERE space_id=$1 AND project_id=$2 ORDER BY number`, spaceID, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskIssue
			if err := rows.Scan(&item.TaskID, &item.Repo, &item.Number, &item.URL, &item.SyncedTitle, &item.SyncedBodyHash, &item.SyncedOpen,
				pq.Array(&item.SyncedLabels), pq.Array(&item.CopiedIssueComments), pq.Array(&item.CopiedTaskComments), &item.UpdatedAt); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func trimList(values []string, most int) []string {
	if len(values) > most {
		return values[len(values)-most:]
	}
	if values == nil {
		return []string{}
	}
	return values
}

func (db *Database) SaveSpaceTaskIssues(ctx context.Context, userID, spaceID, projectID string, links []SpaceTaskIssue) error {
	if len(links) > maxIssueLinks {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var repo string
		var syncing bool
		err := tx.QueryRowContext(ctx, `SELECT p.github_repo,COALESCE(s.issue_sync,false) FROM space_projects p
			LEFT JOIN space_project_setups s ON s.project_id=p.id WHERE p.space_id=$1 AND p.id=$2`, spaceID, projectID).Scan(&repo, &syncing)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if repo == "" || !syncing {
			return ErrSpaceInvalid
		}
		for _, link := range links {
			if link.Number < 1 || !strings.EqualFold(link.Repo, repo) || !strings.HasPrefix(link.URL, "https://github.com/") ||
				utf8.RuneCountInString(link.URL) > 500 || utf8.RuneCountInString(link.SyncedTitle) > 300 || len(link.SyncedBodyHash) > 128 {
				return ErrSpaceInvalid
			}
			var owner string
			err := tx.QueryRowContext(ctx, `SELECT project_id FROM space_tasks WHERE space_id=$1 AND id=$2`, spaceID, link.TaskID).Scan(&owner)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != projectID) {
				return ErrSpaceInvalid
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_issues(task_id,space_id,project_id,repo,number,url,synced_title,synced_body_hash,
					synced_open,synced_labels,copied_issue_comments,copied_task_comments,updated_at)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
				ON CONFLICT (task_id) DO UPDATE SET number=EXCLUDED.number,url=EXCLUDED.url,synced_title=EXCLUDED.synced_title,
					synced_body_hash=EXCLUDED.synced_body_hash,synced_open=EXCLUDED.synced_open,synced_labels=EXCLUDED.synced_labels,
					copied_issue_comments=EXCLUDED.copied_issue_comments,copied_task_comments=EXCLUDED.copied_task_comments,updated_at=now()`,
				link.TaskID, spaceID, projectID, repo, link.Number, link.URL, link.SyncedTitle, link.SyncedBodyHash, link.SyncedOpen,
				pq.Array(trimList(link.SyncedLabels, 40)), pq.Array(trimList(link.CopiedIssueComments, 500)), pq.Array(trimList(link.CopiedTaskComments, 500))); err != nil {
				var pqErr *pq.Error
				if errors.As(err, &pqErr) && pqErr.Code == "23505" {
					return ErrSpaceConflict
				}
				return err
			}
		}
		return nil
	})
}
