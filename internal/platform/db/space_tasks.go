package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

type SpaceTask struct {
	ID              string            `json:"id"`
	SpaceID         string            `json:"space_id"`
	TeamID          string            `json:"team_id"`
	Number          int64             `json:"number"`
	Key             string            `json:"key"`
	Title           string            `json:"title"`
	Description     string            `json:"description"`
	Status          string            `json:"status"`
	Priority        string            `json:"priority"`
	Rank            string            `json:"rank"`
	AssigneeUserID  string            `json:"assignee_user_id,omitempty"`
	ColumnID        string            `json:"column_id,omitempty"`
	Recurrence      json.RawMessage   `json:"recurrence,omitempty"`
	Fields          map[string]string `json:"fields"`
	StartOn         string            `json:"start_on,omitempty"`
	DueOn           string            `json:"due_on,omitempty"`
	ParentTaskID    string            `json:"parent_task_id,omitempty"`
	ProjectID       string            `json:"project_id,omitempty"`
	MilestoneID     string            `json:"milestone_id,omitempty"`
	CycleID         string            `json:"cycle_id,omitempty"`
	Estimate        *int              `json:"estimate,omitempty"`
	CreatedByUserID string            `json:"created_by_user_id,omitempty"`
	LabelIDs        []string          `json:"label_ids"`
	SubtaskCount    int               `json:"subtask_count"`
	SubtasksDone    int               `json:"subtasks_done"`
	// BlockedBy and Blocks count the open tasks that hold this one up, and those that wait for it. Those of another team
	// that is private are left out, since not everyone who reads this may know of them.
	BlockedBy   int        `json:"blocked_by_count"`
	Blocks      int        `json:"blocks_count"`
	CanManage   bool       `json:"can_manage"`
	Revision    int64      `json:"revision"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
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
	Subscribers []string              `json:"subscriber_ids"`
}

type SpaceTaskQuery struct {
	TeamID    string
	ProjectID string
	CycleID   string
	Closed    bool
	Archived  bool
	Before    string
	Limit     int
}

type SpaceTaskPage struct {
	Tasks []SpaceTask `json:"tasks"`
	Next  string      `json:"next,omitempty"`
}

var taskStatuses = map[string]bool{"triage": true, "backlog": true, "todo": true, "in_progress": true, "in_review": true, "done": true, "canceled": true}
var taskPriorities = map[string]bool{"none": true, "low": true, "medium": true, "high": true, "urgent": true}

func taskClosed(status string) bool { return status == "done" || status == "canceled" }

const spaceTaskColumns = `t.id,t.space_id,t.team_id,t.number,team.key,t.title,t.description,t.status,t.priority,t.rank,
	COALESCE(t.assignee_user_id,''),COALESCE(to_char(t.start_on,'YYYY-MM-DD'),''),COALESCE(to_char(t.due_on,'YYYY-MM-DD'),''),
	COALESCE(t.parent_task_id,''),COALESCE(t.created_by_user_id,''),
	COALESCE((SELECT array_agg(l.label_id ORDER BY l.label_id) FROM space_task_label_links l WHERE l.task_id=t.id),'{}'),
	(SELECT count(*) FROM space_tasks s WHERE s.parent_task_id=t.id AND s.archived_at IS NULL AND s.status<>'canceled'),
	(SELECT count(*) FROM space_tasks s WHERE s.parent_task_id=t.id AND s.archived_at IS NULL AND s.status='done'),
	t.revision,t.completed_at,t.archived_at,t.created_at,t.updated_at,COALESCE(t.column_id,''),t.recurrence,
	COALESCE((SELECT json_object_agg(v.field_id,v.value) FROM space_task_field_values v WHERE v.task_id=t.id),'{}'),
	COALESCE(t.project_id,''),COALESCE(t.milestone_id,''),COALESCE(t.cycle_id,''),t.estimate,
	(SELECT count(*) FROM space_task_relations r JOIN space_tasks o ON o.id=r.source_task_id JOIN space_teams ot ON ot.id=o.team_id
		WHERE r.target_task_id=t.id AND r.kind='blocks' AND ` + openRelatedSQL + `),
	(SELECT count(*) FROM space_task_relations r JOIN space_tasks o ON o.id=r.target_task_id JOIN space_teams ot ON ot.id=o.team_id
		WHERE r.source_task_id=t.id AND r.kind='blocks' AND ` + openRelatedSQL + `)`

const openRelatedSQL = `o.archived_at IS NULL AND o.status NOT IN ('done','canceled') AND (o.team_id=t.team_id OR NOT ot.private)`

// taskPlaceSQL narrows tasks to a team, a project and a cycle, each of which may be empty.
const taskPlaceSQL = `t.space_id=$1 AND ($2='' OR t.team_id=$2) AND ($3='' OR t.project_id=$3) AND ($4='' OR t.cycle_id=$4)
	AND NOT (t.team_id=ANY($5)) AND team.archived_at IS NULL`

const spaceTaskJoins = ` FROM space_tasks t JOIN space_teams team ON team.id=t.team_id`

func scanSpaceTask(row interface{ Scan(...any) error }, out *SpaceTask) error {
	var recurrence, fields []byte
	if err := row.Scan(&out.ID, &out.SpaceID, &out.TeamID, &out.Number, &out.Key, &out.Title, &out.Description, &out.Status,
		&out.Priority, &out.Rank, &out.AssigneeUserID, &out.StartOn, &out.DueOn, &out.ParentTaskID,
		&out.CreatedByUserID, pq.Array(&out.LabelIDs), &out.SubtaskCount, &out.SubtasksDone,
		&out.Revision, &out.CompletedAt, &out.ArchivedAt, &out.CreatedAt, &out.UpdatedAt, &out.ColumnID, &recurrence, &fields,
		&out.ProjectID, &out.MilestoneID, &out.CycleID, &out.Estimate, &out.BlockedBy, &out.Blocks); err != nil {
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
	return nil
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
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		if hidden[query.TeamID] {
			return ErrSpaceNotFound
		}
		place := []any{spaceID, query.TeamID, query.ProjectID, query.CycleID, pq.Array(hiddenList(hidden))}
		var rows *sql.Rows
		if query.Archived {
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE `+taskPlaceSQL+`
				AND t.archived_at IS NOT NULL ORDER BY t.archived_at DESC,t.id LIMIT $6`, append(place, maxOpenSpaceTasks)...)
		} else if !query.Closed {
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE `+taskPlaceSQL+`
				AND t.archived_at IS NULL AND t.status NOT IN ('done','canceled') ORDER BY t.status,t.rank,t.id LIMIT $6`, append(place, maxOpenSpaceTasks)...)
		} else {
			limit := query.Limit
			if limit <= 0 || limit > closedTaskPage {
				limit = closedTaskPage
			}
			var before *time.Time
			// Tasks closed together share a time, so the last one that was shown is named too.
			when, shown, _ := strings.Cut(query.Before, ",")
			if when != "" {
				at, err := time.Parse(time.RFC3339Nano, when)
				if err != nil {
					return ErrSpaceInvalid
				}
				before = &at
			}
			rows, err = tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+` WHERE `+taskPlaceSQL+`
				AND t.archived_at IS NULL AND t.status IN ('done','canceled') AND ($6::timestamptz IS NULL OR COALESCE(t.completed_at,t.updated_at) < $6
					OR ($7<>'' AND COALESCE(t.completed_at,t.updated_at)=$6 AND t.id > $7))
				ORDER BY COALESCE(t.completed_at,t.updated_at) DESC,t.id LIMIT $8`, append(place, before, shown, limit+1)...)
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
					page.Next = at.Format(time.RFC3339Nano) + "," + last.ID
				}
				return noteRunTeamsOfTx(ctx, tx, spaceID, page.Tasks)
			}
		}
		if err != nil {
			return err
		}
		if page.Tasks, err = scanSpaceTasks(rows, access, userID); err != nil {
			return err
		}
		return noteRunTeamsOfTx(ctx, tx, spaceID, page.Tasks)
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

func noteRunTeamsOfTx(ctx context.Context, tx *sql.Tx, spaceID string, tasks []SpaceTask) error {
	teamIDs := []string{}
	for _, task := range tasks {
		if !slices.Contains(teamIDs, task.TeamID) {
			teamIDs = append(teamIDs, task.TeamID)
		}
	}
	return noteRunPlacesTx(ctx, tx, spaceID, "team", teamIDs)
}

func (db *Database) SpaceTaskDetail(ctx context.Context, userID, spaceID, taskID string) (*SpaceTaskDetail, error) {
	out := &SpaceTaskDetail{Subtasks: []SpaceTask{}, Comments: []SpaceTaskComment{}, Activity: []SpaceTaskActivity{},
		Relations: []SpaceTaskRelation{}, Links: []SpaceTaskLink{}, Attachments: []SpaceTaskAttachment{}, Ancestors: []SpaceTaskSummary{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		task, err := spaceTaskTx(ctx, tx, access, userID, spaceID, taskID)
		if err != nil {
			return err
		}
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		if hidden[task.TeamID] {
			return ErrSpaceNotFound
		}
		out.Task = *task
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceTaskColumns+spaceTaskJoins+`
			WHERE t.space_id=$1 AND t.parent_task_id=$2 AND t.archived_at IS NULL AND permit_sees($3,'team',t.team_id) ORDER BY t.rank,t.id`, spaceID, taskID, userID)
		if err != nil {
			return err
		}
		if out.Subtasks, err = scanSpaceTasks(rows, access, userID); err != nil {
			return err
		}
		if out.Comments, err = spaceTaskCommentsTx(ctx, tx, access, userID, taskID); err != nil {
			return err
		}
		if out.Activity, err = spaceTaskActivityTx(ctx, tx, userID, taskID); err != nil {
			return err
		}
		if out.Subscribers, err = taskSubscribersTx(ctx, tx, taskID); err != nil {
			return err
		}
		if err := spaceTaskExtrasTx(ctx, tx, userID, spaceID, taskID, out); err != nil {
			return err
		}
		if len(hidden) > 0 {
			if out.Relations, err = visibleRelationsTx(ctx, tx, out.Relations, hidden); err != nil {
				return err
			}
		}
		shown := []string{}
		for _, subtask := range out.Subtasks {
			shown = append(shown, subtask.ID)
		}
		for _, relation := range out.Relations {
			shown = append(shown, relation.Task.ID)
		}
		for _, above := range out.Ancestors {
			shown = append(shown, above.ID)
		}
		return noteRunTasksTx(ctx, tx, spaceID, shown)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
