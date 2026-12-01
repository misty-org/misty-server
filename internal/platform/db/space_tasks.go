package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/lib/pq"
)

type SpaceTask struct {
	ID               string                 `json:"id"`
	SpaceID          string                 `json:"space_id"`
	ProjectID        string                 `json:"project_id"`
	Number           int64                  `json:"number"`
	Key              string                 `json:"key"`
	Title            string                 `json:"title"`
	Description      string                 `json:"description"`
	Status           string                 `json:"status"`
	Priority         string                 `json:"priority"`
	Rank             string                 `json:"rank"`
	AssigneeUserID   string                 `json:"assignee_user_id,omitempty"`
	AssigneeAgentID  string                 `json:"assignee_agent_id,omitempty"`
	AgentThreadID    string                 `json:"agent_thread_id,omitempty"`
	ColumnID         string                 `json:"column_id,omitempty"`
	Recurrence       json.RawMessage        `json:"recurrence,omitempty"`
	Fields           map[string]string      `json:"fields"`
	StartOn          string                 `json:"start_on,omitempty"`
	DueOn            string                 `json:"due_on,omitempty"`
	ParentTaskID     string                 `json:"parent_task_id,omitempty"`
	CreatedByUserID  string                 `json:"created_by_user_id,omitempty"`
	CreatedByAgentID string                 `json:"created_by_agent_id,omitempty"`
	LabelIDs         []string               `json:"label_ids"`
	SubtaskCount     int                    `json:"subtask_count"`
	SubtasksDone     int                    `json:"subtasks_done"`
	PullRequests     []SpaceTaskPullRequest `json:"pull_requests"`
	CanManage        bool                   `json:"can_manage"`
	Revision         int64                  `json:"revision"`
	CompletedAt      *time.Time             `json:"completed_at,omitempty"`
	ArchivedAt       *time.Time             `json:"archived_at,omitempty"`
	CreatedAt        time.Time              `json:"created_at"`
	UpdatedAt        time.Time              `json:"updated_at"`
}

type SpaceTaskPullRequest struct {
	Repo     string     `json:"repo"`
	Number   int        `json:"number"`
	URL      string     `json:"url"`
	Title    string     `json:"title"`
	State    string     `json:"state"`
	Draft    bool       `json:"draft"`
	Branch   string     `json:"branch"`
	Author   string     `json:"author_login"`
	Closes   bool       `json:"closes"`
	MergedAt *time.Time `json:"merged_at,omitempty"`
}

type SpaceTaskDetail struct {
	Task        SpaceTask             `json:"task"`
	Subtasks    []SpaceTask           `json:"subtasks"`
	Comments    []SpaceTaskComment    `json:"comments"`
	Activity    []SpaceTaskActivity   `json:"activity"`
	Relations   []SpaceTaskRelation   `json:"relations"`
	Links       []SpaceTaskLink       `json:"links"`
	Attachments []SpaceTaskAttachment `json:"attachments"`
	Ancestors   []SpaceTaskSummary    `json:"ancestors"`
	TimeEntries []SpaceTaskTimeEntry  `json:"time_entries"`
}

type SpaceTaskQuery struct {
	ProjectID string
	Closed    bool
	Archived  bool
	Before    string
	Limit     int
}

type SpaceTaskPage struct {
	Tasks []SpaceTask `json:"tasks"`
	Next  string      `json:"next,omitempty"`
}

var taskStatuses = map[string]bool{"backlog": true, "todo": true, "in_progress": true, "in_review": true, "done": true, "canceled": true}
var taskPriorities = map[string]bool{"none": true, "low": true, "medium": true, "high": true, "urgent": true}

func taskClosed(status string) bool { return status == "done" || status == "canceled" }

const spaceTaskColumns = `t.id,t.space_id,t.project_id,t.number,p.key,t.title,t.description,t.status,t.priority,t.rank,
	COALESCE(t.assignee_user_id,''),t.assignee_agent_id,t.agent_thread_id,COALESCE(to_char(t.start_on,'YYYY-MM-DD'),''),COALESCE(to_char(t.due_on,'YYYY-MM-DD'),''),
	COALESCE(t.parent_task_id,''),COALESCE(t.created_by_user_id,''),t.created_by_agent_id,
	COALESCE((SELECT array_agg(l.label_id ORDER BY l.label_id) FROM space_task_label_links l WHERE l.task_id=t.id),'{}'),
	(SELECT count(*) FROM space_tasks s WHERE s.parent_task_id=t.id AND s.archived_at IS NULL AND s.status<>'canceled'),
	(SELECT count(*) FROM space_tasks s WHERE s.parent_task_id=t.id AND s.archived_at IS NULL AND s.status='done'),
	COALESCE((SELECT json_agg(json_build_object('repo',r.repo,'number',r.number,'url',r.url,'title',r.title,'state',r.state,
		'draft',r.draft,'branch',r.branch,'author_login',r.author_login,'closes',r.closes,'merged_at',r.merged_at) ORDER BY r.updated_at DESC)
		FROM space_task_pull_requests r WHERE r.task_id=t.id),'[]'),
	t.revision,t.completed_at,t.archived_at,t.created_at,t.updated_at,COALESCE(t.column_id,''),t.recurrence,
	COALESCE((SELECT json_object_agg(v.field_id,v.value) FROM space_task_field_values v WHERE v.task_id=t.id),'{}')`

const spaceTaskJoins = ` FROM space_tasks t JOIN space_projects p ON p.id=t.project_id`

func scanSpaceTask(row interface{ Scan(...any) error }, out *SpaceTask) error {
	var prs, recurrence, fields []byte
	if err := row.Scan(&out.ID, &out.SpaceID, &out.ProjectID, &out.Number, &out.Key, &out.Title, &out.Description, &out.Status,
		&out.Priority, &out.Rank, &out.AssigneeUserID, &out.AssigneeAgentID, &out.AgentThreadID, &out.StartOn, &out.DueOn, &out.ParentTaskID,
		&out.CreatedByUserID, &out.CreatedByAgentID, pq.Array(&out.LabelIDs), &out.SubtaskCount, &out.SubtasksDone, &prs,
		&out.Revision, &out.CompletedAt, &out.ArchivedAt, &out.CreatedAt, &out.UpdatedAt, &out.ColumnID, &recurrence, &fields); err != nil {
		return err
	}
	if len(recurrence) > 0 && string(recurrence) != "null" {
		out.Recurrence = json.RawMessage(recurrence)
	}
	out.Fields = map[string]string{}
	if err := json.Unmarshal(fields, &out.Fields); err != nil {
		return err
	}
	out.Key = out.Key + "-" + strconv.FormatInt(out.Number, 10)
	if out.LabelIDs == nil {
		out.LabelIDs = []string{}
	}
	out.PullRequests = []SpaceTaskPullRequest{}
	return json.Unmarshal(prs, &out.PullRequests)
}

func scanSpaceTasks(rows *sql.Rows, access *memberAccess, userID string) ([]SpaceTask, error) {
	defer rows.Close()
	items := []SpaceTask{}
	for rows.Next() {
		var item SpaceTask
		if err := scanSpaceTask(rows, &item); err != nil {
			return nil, err
		}
		item.CanManage = canManageTaskContent(access, item.CreatedByUserID, userID)
		items = append(items, item)
	}
	return items, rows.Err()
}

func spaceTaskTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, spaceID, taskID string) (*SpaceTask, error) {
	out := &SpaceTask{}
	err := scanSpaceTask(tx.QueryRowContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE t.space_id=$1 AND t.id=$2`, spaceID, taskID), out)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	out.CanManage = canManageTaskContent(access, out.CreatedByUserID, userID)
	return out, nil
}

const maxOpenSpaceTasks = 5000
const closedTaskPage = 50

func (db *Database) SpaceTasks(ctx context.Context, userID, spaceID string, query SpaceTaskQuery) (*SpaceTaskPage, error) {
	page := &SpaceTaskPage{Tasks: []SpaceTask{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		if hidden[query.ProjectID] {
			return ErrSpaceNotFound
		}
		var rows *sql.Rows
		if query.Archived {
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+`
				WHERE t.space_id=$1 AND ($2='' OR t.project_id=$2) AND t.archived_at IS NOT NULL AND p.archived_at IS NULL AND NOT (t.project_id=ANY($4))
				ORDER BY t.archived_at DESC,t.id LIMIT $3`, spaceID, query.ProjectID, maxOpenSpaceTasks, pq.Array(hiddenList(hidden)))
		} else if !query.Closed {
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+`
				WHERE t.space_id=$1 AND ($2='' OR t.project_id=$2) AND t.archived_at IS NULL AND p.archived_at IS NULL
				AND t.status NOT IN ('done','canceled') AND NOT (t.project_id=ANY($4))
				ORDER BY t.status,t.rank,t.id LIMIT $3`, spaceID, query.ProjectID, maxOpenSpaceTasks, pq.Array(hiddenList(hidden)))
		} else {
			limit := query.Limit
			if limit <= 0 || limit > closedTaskPage {
				limit = closedTaskPage
			}
			var before *time.Time
			if query.Before != "" {
				at, err := time.Parse(time.RFC3339Nano, query.Before)
				if err != nil {
					return ErrSpaceInvalid
				}
				before = &at
			}
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+`
				WHERE t.space_id=$1 AND ($2='' OR t.project_id=$2) AND t.archived_at IS NULL AND p.archived_at IS NULL
				AND t.status IN ('done','canceled') AND ($3::timestamptz IS NULL OR COALESCE(t.completed_at,t.updated_at) < $3)
				AND NOT (t.project_id=ANY($5))
				ORDER BY COALESCE(t.completed_at,t.updated_at) DESC,t.id LIMIT $4`, spaceID, query.ProjectID, before, limit+1, pq.Array(hiddenList(hidden)))
			if err == nil {
				page.Tasks, err = scanSpaceTasks(rows, access, userID)
				if err != nil {
					return err
				}
				if len(page.Tasks) > limit {
					page.Tasks = page.Tasks[:limit]
					last := page.Tasks[limit-1]
					at := last.UpdatedAt
					if last.CompletedAt != nil {
						at = *last.CompletedAt
					}
					page.Next = at.Format(time.RFC3339Nano)
				}
				return nil
			}
		}
		if err != nil {
			return err
		}
		page.Tasks, err = scanSpaceTasks(rows, access, userID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func (db *Database) SpaceTaskDetail(ctx context.Context, userID, spaceID, taskID string) (*SpaceTaskDetail, error) {
	out := &SpaceTaskDetail{Subtasks: []SpaceTask{}, Comments: []SpaceTaskComment{}, Activity: []SpaceTaskActivity{},
		Relations: []SpaceTaskRelation{}, Links: []SpaceTaskLink{}, Attachments: []SpaceTaskAttachment{}, Ancestors: []SpaceTaskSummary{}, TimeEntries: []SpaceTaskTimeEntry{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		task, err := spaceTaskTx(ctx, tx, access, userID, spaceID, taskID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		if hidden[task.ProjectID] {
			return ErrSpaceNotFound
		}
		out.Task = *task
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+`
			WHERE t.space_id=$1 AND t.parent_task_id=$2 AND t.archived_at IS NULL ORDER BY t.rank,t.id`, spaceID, taskID)
		if err != nil {
			return err
		}
		if out.Subtasks, err = scanSpaceTasks(rows, access, userID); err != nil {
			return err
		}
		if out.Comments, err = spaceTaskCommentsTx(ctx, tx, access, userID, taskID); err != nil {
			return err
		}
		if out.Activity, err = spaceTaskActivityTx(ctx, tx, taskID); err != nil {
			return err
		}
		if err := spaceTaskExtrasTx(ctx, tx, spaceID, taskID, out); err != nil {
			return err
		}
		if len(hidden) > 0 {
			if out.Relations, err = visibleRelationsTx(ctx, tx, out.Relations, hidden); err != nil {
				return err
			}
		}
		out.TimeEntries, err = spaceTaskTimeTx(ctx, tx, taskID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
