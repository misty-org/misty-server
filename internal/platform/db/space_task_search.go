package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/lib/pq"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceTaskSearchHit struct {
	Task    SpaceTaskSummary `json:"task"`
	Excerpt string           `json:"excerpt"`
	Where   string           `json:"where"`
}

func likePattern(words string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(words)
	return "%" + escaped + "%"
}

func (db *Database) SearchSpaceTasks(ctx context.Context, userID, spaceID, query string) ([]SpaceTaskSearchHit, error) {
	words := strings.TrimSpace(query)
	out := []SpaceTaskSearchHit{}
	if utf8.RuneCountInString(words) < 2 || utf8.RuneCountInString(words) > 200 {
		return out, nil
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		pattern := likePattern(words)
		key := strings.ToUpper(words)
		rows, err := tx.QueryContext(ctx, `SELECT `+taskSummaryColumns+`,
				CASE WHEN t.title ILIKE $2 OR (p.key||'-'||t.number)=$3 THEN 'title' WHEN t.description ILIKE $2 THEN 'description' ELSE 'comment' END,
				CASE WHEN t.title ILIKE $2 OR (p.key||'-'||t.number)=$3 THEN '' WHEN t.description ILIKE $2 THEN left(t.description,400)
					ELSE COALESCE((SELECT left(c.body,400) FROM space_task_comments c WHERE c.task_id=t.id AND c.body ILIKE $2 ORDER BY c.created_at DESC LIMIT 1),'') END
			FROM space_tasks t JOIN space_projects p ON p.id=t.project_id
			WHERE t.space_id=$1 AND t.archived_at IS NULL AND p.archived_at IS NULL AND NOT (t.project_id=ANY($4)) AND (
				t.title ILIKE $2 OR t.description ILIKE $2 OR (p.key||'-'||t.number)=$3
				OR EXISTS(SELECT 1 FROM space_task_comments c WHERE c.task_id=t.id AND c.body ILIKE $2))
			ORDER BY ((p.key||'-'||t.number)=$3) DESC,(t.title ILIKE $2) DESC,t.updated_at DESC LIMIT 25`, spaceID, pattern, key, pq.Array(hiddenList(hidden)))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hit SpaceTaskSearchHit
			if err := scanTaskSummary(rows, &hit.Task, &hit.Where, &hit.Excerpt); err != nil {
				return err
			}
			out = append(out, hit)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type SpaceTaskFeedItem struct {
	ID          string           `json:"id"`
	Kind        string           `json:"kind"`
	Task        SpaceTaskSummary `json:"task"`
	ActorUserID string           `json:"actor_user_id,omitempty"`
	Data        json.RawMessage  `json:"data,omitempty"`
	Body        string           `json:"body,omitempty"`
	ActorBotID  string           `json:"actor_bot_id,omitempty"`
	ActorRunID  string           `json:"actor_run_id,omitempty"`
	CreatedAt   time.Time        `json:"created_at"`
}

func (db *Database) SpaceTaskFeed(ctx context.Context, userID, spaceID string, mine bool, mention string) ([]SpaceTaskFeedItem, error) {
	out := []SpaceTaskFeedItem{}
	mention = strings.TrimSpace(mention)
	if utf8.RuneCountInString(mention) > 80 {
		mention = ""
	}
	pattern := ""
	if mention != "" {
		pattern = likePattern("@" + mention)
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT * FROM (
				SELECT 'a'||a.id::text,a.kind,`+taskSummaryColumns+`,COALESCE(a.actor_user_id,''),a.data::text,'',
					CASE WHEN a.actor_user_id=$3 THEN COALESCE(a.actor_bot_id,'') ELSE '' END,
					CASE WHEN a.actor_user_id=$3 THEN COALESCE(a.actor_run_id,'') ELSE '' END,
					a.created_at
				FROM space_task_activity a JOIN space_tasks t ON t.id=a.task_id JOIN space_projects p ON p.id=t.project_id
				WHERE a.space_id=$1 AND a.created_at>now()-interval '30 days' AND t.archived_at IS NULL AND NOT (t.project_id=ANY($5))
				  AND (NOT $2 OR (t.assignee_user_id=$3 AND COALESCE(a.actor_user_id,'')<>$3))
				UNION ALL
				SELECT 'c'||c.id,'comment',`+taskSummaryColumns+`,COALESCE(c.author_user_id,''),'{}',left(c.body,500),'','',c.created_at
				FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id JOIN space_projects p ON p.id=t.project_id
				WHERE c.space_id=$1 AND c.created_at>now()-interval '30 days' AND t.archived_at IS NULL AND NOT (t.project_id=ANY($5))
				  AND (NOT $2 OR (COALESCE(c.author_user_id,'')<>$3 AND (t.assignee_user_id=$3 OR ($4<>'' AND c.body ILIKE $4))))
			) feed ORDER BY 15 DESC LIMIT 100`, spaceID, mine, userID, pattern, pq.Array(hiddenList(hidden)))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskFeedItem
			var data string
			var number int64
			if err := rows.Scan(&item.ID, &item.Kind, &item.Task.ID, &item.Task.Key, &number, &item.Task.Title, &item.Task.Status, &item.Task.Priority,
				&item.Task.AssigneeUserID, &item.ActorUserID, &data, &item.Body, &item.ActorBotID, &item.ActorRunID, &item.CreatedAt); err != nil {
				return err
			}
			item.Task.Key = item.Task.Key + "-" + strconv.FormatInt(number, 10)
			if data != "" && data != "{}" {
				item.Data = json.RawMessage(data)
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
