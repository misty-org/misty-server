package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type GitHubPullRequestEvent struct {
	Repo          string     `json:"-"`
	Number        int        `json:"number"`
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	Branch        string     `json:"branch"`
	Author        string     `json:"author_login"`
	Draft         bool       `json:"draft"`
	Merged        bool       `json:"merged"`
	Closed        bool       `json:"closed"`
	MergedAt      *time.Time `json:"merged_at"`
	ReviewRequest bool       `json:"review_requested"`
}

var (
	taskKeyPattern     = regexp.MustCompile(`(?i)\b([a-z][a-z0-9]{1,4})-([0-9]{1,9})\b`)
	taskClosingPattern = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+([a-z][a-z0-9]{1,4})-([0-9]{1,9})\b`)
)

type taskMention struct {
	key    string
	number int64
}

func taskMentions(texts ...string) (map[taskMention]bool, map[taskMention]bool) {
	named, closing := map[taskMention]bool{}, map[taskMention]bool{}
	for _, text := range texts {
		for _, match := range taskKeyPattern.FindAllStringSubmatch(text, 50) {
			if number, err := strconv.ParseInt(match[2], 10, 64); err == nil {
				named[taskMention{strings.ToUpper(match[1]), number}] = true
			}
		}
		for _, match := range taskClosingPattern.FindAllStringSubmatch(text, 50) {
			if number, err := strconv.ParseInt(match[2], 10, 64); err == nil {
				closing[taskMention{strings.ToUpper(match[1]), number}] = true
			}
		}
	}
	return named, closing
}

type taskForPR struct {
	id, spaceID, status string
	closes              bool
}

const maxReportedPullRequests = 100

func (db *Database) ApplyProjectPullRequests(ctx context.Context, userID, spaceID, projectID string, events []GitHubPullRequestEvent) (int, error) {
	if len(events) > maxReportedPullRequests {
		return 0, ErrSpaceInvalid
	}
	moved := 0
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var repo, key string
		err := tx.QueryRowContext(ctx, `SELECT github_repo,key FROM space_projects WHERE space_id=$1 AND id=$2 AND archived_at IS NULL`, spaceID, projectID).Scan(&repo, &key)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if repo == "" {
			return ErrSpaceInvalid
		}
		for _, event := range events {
			if event.Number < 1 {
				return ErrSpaceInvalid
			}
			event.Repo = repo
			event.URL = "https://github.com/" + repo + "/pull/" + strconv.Itoa(event.Number)
			named, closing := taskMentions(event.Title, event.Body, event.Branch)
			for mention := range named {
				if mention.key != key {
					continue
				}
				var task taskForPR
				err := tx.QueryRowContext(ctx, `SELECT id,space_id,status FROM space_tasks WHERE project_id=$1 AND number=$2 AND archived_at IS NULL FOR UPDATE`,
					projectID, mention.number).Scan(&task.id, &task.spaceID, &task.status)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				task.closes = closing[mention]
				changed, err := applyPullRequestToTaskTx(ctx, tx, userID, task, event)
				if err != nil {
					return err
				}
				if changed {
					moved++
				}
			}
		}
		return nil
	})
	return moved, err
}

func pullRequestState(event GitHubPullRequestEvent) string {
	switch {
	case event.Merged:
		return "merged"
	case event.Closed:
		return "closed"
	default:
		return "open"
	}
}

func applyPullRequestToTaskTx(ctx context.Context, tx *sql.Tx, userID string, task taskForPR, event GitHubPullRequestEvent) (bool, error) {
	state := pullRequestState(event)
	var oldState, oldTitle, oldBranch string
	var oldDraft, oldCloses bool
	err := tx.QueryRowContext(ctx, `SELECT state,title,branch,draft,closes FROM space_task_pull_requests WHERE task_id=$1 AND repo=$2 AND number=$3`,
		task.id, event.Repo, event.Number).Scan(&oldState, &oldTitle, &oldBranch, &oldDraft, &oldCloses)
	existed := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	title, branch := truncateRunes(event.Title, 300), truncateRunes(event.Branch, 255)
	next := task.status
	switch {
	case event.Merged && task.closes && !taskClosed(task.status):
		next = "done"
	case state == "open" && event.ReviewRequest && (task.status == "backlog" || task.status == "todo" || task.status == "in_progress"):
		next = "in_review"
	case state == "open" && !event.Draft && !existed && (task.status == "backlog" || task.status == "todo"):
		next = "in_progress"
	case state == "open" && !event.Draft && existed && oldDraft && (task.status == "backlog" || task.status == "todo"):
		next = "in_progress"
	}
	ruleColumn, ruleKind, err := pullRequestRuleTx(ctx, tx, task.id, event, state, existed, oldState)
	if err != nil {
		return false, err
	}
	if ruleColumn != "" {
		next = ruleKind
	}
	same := existed && oldState == state && oldTitle == title && oldBranch == branch && oldDraft == event.Draft && oldCloses == task.closes
	if same && next == task.status && ruleColumn == "" {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_pull_requests(space_id,task_id,repo,number,url,title,state,draft,branch,author_login,closes,merged_at,updated_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
		ON CONFLICT (task_id,repo,number) DO UPDATE SET url=EXCLUDED.url,title=EXCLUDED.title,state=EXCLUDED.state,draft=EXCLUDED.draft,
		branch=EXCLUDED.branch,author_login=EXCLUDED.author_login,closes=EXCLUDED.closes,merged_at=EXCLUDED.merged_at,updated_at=now()`,
		task.spaceID, task.id, event.Repo, event.Number, event.URL, title, state, event.Draft, branch,
		truncateRunes(event.Author, 100), task.closes, event.MergedAt); err != nil {
		return false, err
	}
	actor := taskActor{github: truncateRunes(event.Author, 100)}
	data := map[string]any{"repo": event.Repo, "number": event.Number, "state": state}
	if !existed {
		if err := recordTaskActivityTx(ctx, tx, task.spaceID, task.id, actor, "pr_linked", data); err != nil {
			return false, err
		}
	} else if oldState != state {
		if err := recordTaskActivityTx(ctx, tx, task.spaceID, task.id, actor, "pr_"+state, data); err != nil {
			return false, err
		}
	}
	if ruleColumn != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET column_id=$2 WHERE id=$1`, task.id, ruleColumn); err != nil {
			return false, err
		}
	}
	if next != task.status {
		var projectID string
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM space_tasks WHERE id=$1`, task.id).Scan(&projectID); err != nil {
			return false, err
		}
		rank, err := taskRankLastTx(ctx, tx, projectID, next)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET status=$2,rank=$3,completed_at=CASE WHEN $4 THEN COALESCE(completed_at,now()) END,
			column_id=CASE WHEN $5<>'' THEN $5 ELSE (SELECT c.id FROM space_project_columns c WHERE c.project_id=space_tasks.project_id AND c.kind=$2 ORDER BY c.position,c.id LIMIT 1) END
			WHERE id=$1`, task.id, next, rank, taskClosed(next), ruleColumn); err != nil {
			return false, err
		}
		if err := recordTaskActivityTx(ctx, tx, task.spaceID, task.id, actor, "status", map[string]any{"from": task.status, "to": next, "by_pr": event.Number}); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET revision=revision+1,updated_at=now() WHERE id=$1`, task.id); err != nil {
		return false, err
	}
	out := &SpaceTask{}
	if err := scanSpaceTask(tx.QueryRowContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE t.id=$1`, task.id), out); err != nil {
		return false, err
	}
	return true, recordTaskEventTx(ctx, tx, task.spaceID, userID, "task.updated", out)
}

var pullRequestURLPattern = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100})/pull/([0-9]{1,9})/?$`)

func ParsePullRequestURL(raw string) (string, int, bool) {
	match := pullRequestURLPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return "", 0, false
	}
	number, err := strconv.Atoi(match[2])
	if err != nil || number < 1 {
		return "", 0, false
	}
	return match[1], number, true
}

func (db *Database) LinkSpaceTaskPullRequest(ctx context.Context, userID, spaceID, taskID, asAgent string, event GitHubPullRequestEvent) (*SpaceTask, error) {
	var out *SpaceTask
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		actor, err := taskActorFor(ctx, tx, userID, spaceID, asAgent)
		if err != nil {
			return err
		}
		task, err := spaceTaskTx(ctx, tx, access, userID, spaceID, taskID)
		if err != nil {
			return err
		}
		var repo string
		if err := tx.QueryRowContext(ctx, `SELECT github_repo FROM space_projects WHERE space_id=$1 AND id=$2`, spaceID, task.ProjectID).Scan(&repo); err != nil {
			return err
		}
		if repo == "" {
			return ErrSpaceInvalid
		}
		state := pullRequestState(event)
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_pull_requests(space_id,task_id,repo,number,url,title,state,draft,branch,author_login,merged_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			ON CONFLICT (task_id,repo,number) DO UPDATE SET title=CASE WHEN EXCLUDED.title='' THEN space_task_pull_requests.title ELSE EXCLUDED.title END,
			state=EXCLUDED.state,draft=EXCLUDED.draft,branch=EXCLUDED.branch,merged_at=EXCLUDED.merged_at,updated_at=now()`,
			spaceID, taskID, event.Repo, event.Number, event.URL, truncateRunes(event.Title, 300), state, event.Draft,
			truncateRunes(event.Branch, 255), truncateRunes(event.Author, 100), event.MergedAt); err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "pr_linked", map[string]any{"repo": event.Repo, "number": event.Number, "state": state}); err != nil {
			return err
		}
		if state == "open" && !event.Draft && (task.Status == "backlog" || task.Status == "todo") {
			input := SpaceTaskInput{Status: stringPointer("in_progress")}
			if err := applySpaceTaskInputTx(ctx, tx, spaceID, taskID, actor, input, true); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET revision=revision+1,updated_at=now() WHERE id=$1`, taskID); err != nil {
			return err
		}
		if out, err = spaceTaskTx(ctx, tx, access, userID, spaceID, taskID); err != nil {
			return err
		}
		return recordTaskEventTx(ctx, tx, spaceID, userID, "task.updated", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func stringPointer(value string) *string { return &value }

func truncateRunes(value string, most int) string {
	runes := []rune(value)
	if len(runes) <= most {
		return value
	}
	return string(runes[:most])
}
