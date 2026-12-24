package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	PushCodeTasks = "tasks"

	taskWait = 30 * time.Second

	// A phone hears of due dates in its owner's morning, and never at night.
	dueFromHour, dueUntilHour = 9, 21

	maxDueNews = 5000
)

// daysAhead turns a phone's choice into how many days before a due date it is told.
const daysAhead = `(CASE COALESCE(f.due,'day_before') WHEN 'day' THEN 0 WHEN 'day_before' THEN 1 WHEN 'three_days' THEN 3 ELSE NULL END)`

// taskNewsWanted holds for news (n) that a phone's filter (f) lets through.
const taskNewsWanted = `CASE n.kind WHEN 'due' THEN n.days_left<=` + daysAhead + `
	WHEN 'comment' THEN COALESCE(f.tasks,'all')='all' ELSE COALESCE(f.tasks,'all')<>'off' END
	AND NOT n.space_id=ANY(COALESCE(f.muted,'{}'))`

type taskNews struct {
	userID, taskID, spaceID, kind, about string
}

func addTaskNewsTx(ctx context.Context, tx *sql.Tx, news []taskNews) error {
	for _, item := range news {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_push_news(user_id,task_id,space_id,kind,about) VALUES($1,$2,$3,$4,$5)
			ON CONFLICT(user_id,task_id,kind,about) DO UPDATE SET at=now()`, item.userID, item.taskID, item.spaceID, item.kind, item.about); err != nil {
			return err
		}
	}
	return nil
}

// queueTasksPushTx tells the phones of these people that there is something new about their tasks.
func queueTasksPushTx(ctx context.Context, tx *sql.Tx, users []string, wait time.Duration, message PushMessage) error {
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `WITH due AS (
			SELECT t.id,now()+make_interval(secs => $7) AS at FROM session_push_targets t
			JOIN sessions s ON s.token_hash=t.session_hash AND s.user_id=t.user_id
			LEFT JOIN session_push_filters f ON f.session_hash=t.session_hash
			WHERE t.user_id=ANY($6) AND t.kind=ANY($5)
				AND s.expires_at>now() AND s.last_used_at>now()-make_interval(secs => $8)
				AND EXISTS (SELECT 1 FROM task_push_news n WHERE n.user_id=t.user_id AND n.at>t.tasks_seen_at AND `+taskNewsWanted+`)
		)`+joinWaitingPush,
		message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
		pq.Array(users), wait.Seconds(), accounts.SessionIdleTTL.Seconds())
	return err
}

// QueueTasksPush tells someone's phones what is new about their tasks, such as one that was just given to them.
func (db *Database) QueueTasksPush(ctx context.Context, userID string, message PushMessage) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		return queueTasksPushTx(ctx, tx, []string{userID}, taskWait, message)
	})
}

var mentionPattern = regexp.MustCompile(`@([A-Za-z0-9_]{3,30})`)

// mentionedNames are the usernames a comment names. A comment holds them as plain words.
func mentionedNames(body string) []string {
	names, seen := []string{}, map[string]bool{}
	for _, match := range mentionPattern.FindAllStringSubmatch(body, 100) {
		name := strings.ToLower(match[1])
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// QueueTaskCommentPush tells whoever a comment names, and the person the task belongs to.
func (db *Database) QueueTaskCommentPush(ctx context.Context, spaceID string, comment *SpaceTaskComment, message PushMessage) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT u.id,lower(u.username)=ANY($4) FROM space_tasks t
			JOIN project_members pm ON pm.project_id=t.project_id AND pm.space_id=t.space_id
			JOIN space_members m ON m.space_id=pm.space_id AND m.user_id=pm.user_id
			JOIN users u ON u.id=pm.user_id
			WHERE t.space_id=$1 AND t.id=$2 AND u.id<>$3 AND (lower(u.username)=ANY($4) OR u.id=t.assignee_user_id)`,
			spaceID, comment.TaskID, comment.AuthorUserID, pq.Array(mentionedNames(comment.Body)))
		if err != nil {
			return err
		}
		defer rows.Close()
		news, users := []taskNews{}, []string{}
		for rows.Next() {
			var id string
			var named bool
			if err := rows.Scan(&id, &named); err != nil {
				return err
			}
			kind := "comment"
			if named {
				kind = "mention"
			}
			news, users = append(news, taskNews{id, comment.TaskID, spaceID, kind, comment.ID}), append(users, id)
		}
		if err := rows.Err(); err != nil || len(users) == 0 {
			return err
		}
		if err := addTaskNewsTx(ctx, tx, news); err != nil {
			return err
		}
		return queueTasksPushTx(ctx, tx, users, taskWait, message)
	})
}

// QueueDueTasksPush tells people once each day, in their morning, of tasks that are due soon or late. It answers how
// many tasks that was, and drops news nobody can be told any more.
func (db *Database) QueueDueTasksPush(ctx context.Context, now time.Time, message PushMessage) (int, error) {
	told := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_push_news WHERE at<$1::timestamptz-make_interval(secs => $2)`,
			now, 2*pushDigestAge.Seconds()); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH phones AS (
				SELECT DISTINCT t.user_id,($1::timestamptz AT TIME ZONE COALESCE(zone.name,'UTC')) AS local
				FROM session_push_targets t
				LEFT JOIN session_push_filters f ON f.session_hash=t.session_hash
				LEFT JOIN owner_calendar_settings c ON c.owner_user_id=t.user_id
				LEFT JOIN pg_timezone_names zone ON zone.name=COALESCE(NULLIF(f.timezone,''),c.timezone)
				WHERE COALESCE(f.due,'day_before')<>'off'
			)
			INSERT INTO task_push_news(user_id,task_id,space_id,kind,about,days_left,at)
			SELECT DISTINCT ON (task.assignee_user_id,task.id) task.assignee_user_id,task.id,task.space_id,'due',phones.local::date::text,
				task.due_on-phones.local::date,$1
			FROM phones JOIN space_tasks task ON task.assignee_user_id=phones.user_id
			JOIN project_members pm ON pm.project_id=task.project_id AND pm.user_id=task.assignee_user_id
			JOIN space_members m ON m.space_id=task.space_id AND m.user_id=task.assignee_user_id
			WHERE task.due_on IS NOT NULL AND task.archived_at IS NULL AND task.completed_at IS NULL
				AND task.due_on<=phones.local::date+3
				AND extract(hour FROM phones.local)>=$2 AND extract(hour FROM phones.local)<$3
			ORDER BY task.assignee_user_id,task.id,phones.local DESC LIMIT $4
			ON CONFLICT(user_id,task_id,kind,about) DO NOTHING RETURNING user_id`, now, dueFromHour, dueUntilHour, maxDueNews)
		if err != nil {
			return err
		}
		defer rows.Close()
		users, seen := []string{}, map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			told++
			if !seen[id] {
				seen[id] = true
				users = append(users, id)
			}
		}
		if err := rows.Err(); err != nil || len(users) == 0 {
			return err
		}
		return queueTasksPushTx(ctx, tx, users, 0, message)
	})
	return told, err
}

// TasksPushDigest counts what is new about someone's tasks since they last had Misty open on a phone.
type TasksPushDigest struct {
	Assigned, Mentions, Comments, Due int
	// Task and Space are set when the notice is about one task only.
	Task, Space string
	Quiet       bool
}

func (d TasksPushDigest) Total() int { return d.Assigned + d.Mentions + d.Comments + d.Due }

func (db *Database) TasksPushDigest(ctx context.Context, targetID string) (TasksPushDigest, error) {
	var out TasksPushDigest
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var tasks int
		var news bool
		var task, space sql.NullString
		// Someone may have finished the task, given it away or lost its project since.
		err := tx.QueryRowContext(ctx, `WITH target AS (
				SELECT t.id,t.user_id,t.session_hash,t.tasks_seen_at AS seen,
					(SELECT alerted_at FROM push_shown p WHERE p.target_id=t.id AND p.collapse=$2) AS alerted
				FROM session_push_targets t WHERE t.id=$1
			), told AS (
				SELECT n.* FROM target JOIN task_push_news n ON n.user_id=target.user_id
				JOIN space_tasks task ON task.id=n.task_id AND task.archived_at IS NULL
				JOIN project_members pm ON pm.project_id=task.project_id AND pm.user_id=n.user_id
				JOIN space_members m ON m.space_id=task.space_id AND m.user_id=n.user_id
				LEFT JOIN session_push_filters f ON f.session_hash=target.session_hash
				WHERE n.at>GREATEST(target.seen,now()-make_interval(secs => $3)) AND `+taskNewsWanted+`
					AND (n.kind<>'assigned' OR task.assignee_user_id=n.user_id)
					AND (n.kind<>'due' OR task.assignee_user_id=n.user_id AND task.completed_at IS NULL)
			)
			SELECT (SELECT count(*) FROM told WHERE kind='assigned'),(SELECT count(*) FROM told WHERE kind='mention'),
				(SELECT count(*) FROM told WHERE kind='comment'),(SELECT count(DISTINCT task_id) FROM told WHERE kind='due'),
				(SELECT count(DISTINCT task_id) FROM told),(SELECT min(task_id) FROM told),(SELECT min(space_id) FROM told),
				EXISTS (SELECT 1 FROM told WHERE at>COALESCE(target.alerted,target.seen)),
				COALESCE(target.alerted>now()-make_interval(secs => $4),false)
			FROM target`, targetID, PushCodeTasks, pushDigestAge.Seconds(), quietAfterAlert.Seconds()).
			Scan(&out.Assigned, &out.Mentions, &out.Comments, &out.Due, &tasks, &task, &space, &news, &out.Quiet)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !news {
			out = TasksPushDigest{}
			return nil
		}
		if tasks == 1 {
			out.Task, out.Space = task.String, space.String
		}
		return nil
	})
	return out, err
}
