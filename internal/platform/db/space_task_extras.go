package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceTaskSummary struct {
	ID              string `json:"id"`
	Key             string `json:"key"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	Priority        string `json:"priority"`
	AssigneeUserID  string `json:"assignee_user_id,omitempty"`
	AssigneeAgentID string `json:"assignee_agent_id,omitempty"`
}

type SpaceTaskRelation struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Direction string           `json:"direction"`
	Task      SpaceTaskSummary `json:"task"`
	CreatedAt time.Time        `json:"created_at"`
}

type SpaceTaskLink struct {
	ID               string    `json:"id"`
	URL              string    `json:"url"`
	Title            string    `json:"title"`
	CreatedByUserID  string    `json:"created_by_user_id,omitempty"`
	CreatedByAgentID string    `json:"created_by_agent_id,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

type SpaceTaskAttachment struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	MIMEType       string    `json:"mime_type"`
	ByteSize       int64     `json:"byte_size"`
	UploaderUserID string    `json:"uploader_user_id"`
	CreatedAt      time.Time `json:"created_at"`
}

type SpaceTaskRelationInput struct {
	TaskID  string `json:"task_id"`
	Kind    string `json:"kind"`
	AsAgent string `json:"as_agent"`
}

type SpaceTaskLinkInput struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	AsAgent string `json:"as_agent"`
}

type SpaceTaskAttachInput struct {
	AttachmentIDs []string `json:"attachment_ids"`
}

type SpaceTaskMoveInput struct {
	ProjectID string `json:"project_id"`
	Status    string `json:"status"`
	AsAgent   string `json:"as_agent"`
}

type SpaceTaskDuplicateInput struct {
	Title   string `json:"title"`
	AsAgent string `json:"as_agent"`
}

const maxTaskRelations = 200
const maxTaskLinks = 100
const maxTaskAttachments = 100

const taskSummaryColumns = `t.id,p.key,t.number,t.title,t.status,t.priority,COALESCE(t.assignee_user_id,''),t.assignee_agent_id`

func scanTaskSummary(row interface{ Scan(...any) error }, out *SpaceTaskSummary, extra ...any) error {
	var number int64
	if err := row.Scan(append([]any{&out.ID, &out.Key, &number, &out.Title, &out.Status, &out.Priority, &out.AssigneeUserID, &out.AssigneeAgentID}, extra...)...); err != nil {
		return err
	}
	out.Key = out.Key + "-" + strconv.FormatInt(number, 10)
	return nil
}

func spaceTaskExtrasTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, out *SpaceTaskDetail) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskSummaryColumns+`,r.id,r.kind,CASE WHEN r.source_task_id=$2 THEN 'out' ELSE 'in' END,r.created_at
		FROM space_task_relations r
		JOIN space_tasks t ON t.id=CASE WHEN r.source_task_id=$2 THEN r.target_task_id ELSE r.source_task_id END
		JOIN space_projects p ON p.id=t.project_id
		WHERE r.space_id=$1 AND (r.source_task_id=$2 OR r.target_task_id=$2) ORDER BY r.created_at,r.id LIMIT $3`, spaceID, taskID, maxTaskRelations)
	if err != nil {
		return err
	}
	for rows.Next() {
		var item SpaceTaskRelation
		if err := scanTaskSummary(rows, &item.Task, &item.ID, &item.Kind, &item.Direction, &item.CreatedAt); err != nil {
			rows.Close()
			return err
		}
		out.Relations = append(out.Relations, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	links, err := tx.QueryContext(ctx, `SELECT id,url,title,COALESCE(created_by_user_id,''),created_by_agent_id,created_at
		FROM space_task_links WHERE task_id=$1 ORDER BY created_at,id LIMIT $2`, taskID, maxTaskLinks)
	if err != nil {
		return err
	}
	for links.Next() {
		var item SpaceTaskLink
		if err := links.Scan(&item.ID, &item.URL, &item.Title, &item.CreatedByUserID, &item.CreatedByAgentID, &item.CreatedAt); err != nil {
			links.Close()
			return err
		}
		out.Links = append(out.Links, item)
	}
	if err := links.Close(); err != nil {
		return err
	}
	files, err := tx.QueryContext(ctx, `SELECT a.id,a.display_name,COALESCE(b.server_detected_mime_type,''),b.byte_size,a.uploader_user_id,a.created_at
		FROM space_message_attachments a JOIN library_files f ON f.id=a.file_id JOIN library_blobs b ON b.id=f.blob_id
		WHERE a.space_id=$1 AND a.task_id=$2 AND a.lifecycle_state='ready' ORDER BY a.created_at,a.id LIMIT $3`, spaceID, taskID, maxTaskAttachments)
	if err != nil {
		return err
	}
	for files.Next() {
		var item SpaceTaskAttachment
		if err := files.Scan(&item.ID, &item.Name, &item.MIMEType, &item.ByteSize, &item.UploaderUserID, &item.CreatedAt); err != nil {
			files.Close()
			return err
		}
		out.Attachments = append(out.Attachments, item)
	}
	if err := files.Close(); err != nil {
		return err
	}
	ancestors, err := tx.QueryContext(ctx, `WITH RECURSIVE up(id,depth) AS (
			SELECT parent_task_id,1 FROM space_tasks WHERE id=$1 AND parent_task_id IS NOT NULL
			UNION ALL SELECT s.parent_task_id,u.depth+1 FROM space_tasks s JOIN up u ON s.id=u.id WHERE s.parent_task_id IS NOT NULL AND u.depth<64)
		SELECT `+taskSummaryColumns+` FROM up JOIN space_tasks t ON t.id=up.id JOIN space_projects p ON p.id=t.project_id ORDER BY up.depth DESC`, taskID)
	if err != nil {
		return err
	}
	defer ancestors.Close()
	for ancestors.Next() {
		var item SpaceTaskSummary
		if err := scanTaskSummary(ancestors, &item); err != nil {
			return err
		}
		out.Ancestors = append(out.Ancestors, item)
	}
	return ancestors.Err()
}

func (db *Database) touchSpaceTask(ctx context.Context, userID, spaceID, taskID, asAgent string,
	change func(tx *sql.Tx, access *memberAccess, actor taskActor, creator string) error) (*SpaceTask, error) {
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
		var creator string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,'') FROM space_tasks WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, taskID).Scan(&creator)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := change(tx, access, actor, creator); err != nil {
			return err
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

func taskKeyTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string) (string, error) {
	var key string
	var number int64
	err := tx.QueryRowContext(ctx, `SELECT p.key,t.number FROM space_tasks t JOIN space_projects p ON p.id=t.project_id
		WHERE t.space_id=$1 AND t.id=$2`, spaceID, taskID).Scan(&key, &number)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSpaceInvalid
	}
	return key + "-" + strconv.FormatInt(number, 10), err
}

func (db *Database) AddSpaceTaskRelation(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskRelationInput) (*SpaceTask, error) {
	kind := input.Kind
	source, target := taskID, strings.TrimSpace(input.TaskID)
	switch kind {
	case "blocks", "related":
	case "blocked_by":
		kind, source, target = "blocks", target, taskID
	default:
		return nil, ErrSpaceInvalid
	}
	if target == "" || source == target {
		return nil, ErrSpaceInvalid
	}
	other := target
	if other == taskID {
		other = source
	}
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, input.AsAgent, func(tx *sql.Tx, access *memberAccess, actor taskActor, _ string) error {
		otherProjects, err := taskProjectsTx(ctx, tx, []string{other})
		if err != nil {
			return err
		}
		if otherProjects[other] == "" {
			return ErrSpaceNotFound
		}
		if err := requireProjectVisibleTx(ctx, tx, access, userID, otherProjects[other]); err != nil {
			return err
		}
		key, err := taskKeyTx(ctx, tx, spaceID, other)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_relations WHERE source_task_id=$1 OR target_task_id=$1`, taskID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTaskRelations {
			return ErrSpaceInvalid
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO space_task_relations(id,space_id,source_task_id,target_task_id,kind,created_by_user_id,created_by_agent_id)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, "space_task_relation_"+uuid.NewString(), spaceID, source, target, kind, taskActorUser(actor), actor.agentID)
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return ErrSpaceConflict
		}
		if err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "relation", map[string]any{"kind": input.Kind, "task": key, "added": true})
	})
}

func (db *Database) RemoveSpaceTaskRelation(ctx context.Context, userID, spaceID, taskID, relationID, asAgent string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, asAgent, func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		var source, target, kind string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_task_relations WHERE id=$1 AND space_id=$2 AND (source_task_id=$3 OR target_task_id=$3)
			RETURNING source_task_id,target_task_id,kind`, relationID, spaceID, taskID).Scan(&source, &target, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		other, shown := target, kind
		if target == taskID {
			other = source
			if kind == "blocks" {
				shown = "blocked_by"
			}
		}
		key, err := taskKeyTx(ctx, tx, spaceID, other)
		if err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "relation", map[string]any{"kind": shown, "task": key, "added": false})
	})
}

func normalizeTaskLink(input SpaceTaskLinkInput) (string, string, error) {
	raw := strings.TrimSpace(input.URL)
	title := strings.Join(strings.Fields(input.Title), " ")
	if raw == "" || utf8.RuneCountInString(raw) > 2000 || utf8.RuneCountInString(title) > 200 {
		return "", "", ErrSpaceInvalid
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return "", "", ErrSpaceInvalid
	}
	switch strings.ToLower(parsed.Scheme) {
	case "javascript", "data", "vbscript", "file", "blob":
		return "", "", ErrSpaceInvalid
	case "http", "https":
		if parsed.Host == "" {
			return "", "", ErrSpaceInvalid
		}
	}
	return raw, title, nil
}

func (db *Database) AddSpaceTaskLink(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskLinkInput) (*SpaceTask, error) {
	link, title, err := normalizeTaskLink(input)
	if err != nil {
		return nil, err
	}
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, input.AsAgent, func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_links WHERE task_id=$1`, taskID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTaskLinks {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_links(id,space_id,task_id,url,title,created_by_user_id,created_by_agent_id)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, "space_task_link_"+uuid.NewString(), spaceID, taskID, link, title, taskActorUser(actor), actor.agentID); err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "link", map[string]any{"url": link, "title": title, "added": true})
	})
}

func (db *Database) RemoveSpaceTaskLink(ctx context.Context, userID, spaceID, taskID, linkID, asAgent string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, asAgent, func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		var link, title string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_task_links WHERE id=$1 AND task_id=$2 RETURNING url,title`, linkID, taskID).Scan(&link, &title)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "link", map[string]any{"url": link, "title": title, "added": false})
	})
}

func (db *Database) AttachSpaceTaskFiles(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskAttachInput) (*SpaceTask, error) {
	if len(input.AttachmentIDs) == 0 || len(input.AttachmentIDs) > maxTaskAttachments {
		return nil, ErrSpaceInvalid
	}
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_message_attachments WHERE task_id=$1 AND lifecycle_state='ready'`, taskID).Scan(&count); err != nil {
			return err
		}
		if count+len(input.AttachmentIDs) > maxTaskAttachments {
			return ErrSpaceInvalid
		}
		rows, err := tx.QueryContext(ctx, `UPDATE space_message_attachments SET task_id=$1
			WHERE space_id=$2 AND id=ANY($3) AND uploader_user_id=$4 AND message_id IS NULL AND task_id IS NULL AND lifecycle_state='ready'
			RETURNING display_name`, taskID, spaceID, pq.Array(input.AttachmentIDs), userID)
		if err != nil {
			return err
		}
		names := []string{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			names = append(names, name)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(names) != len(input.AttachmentIDs) {
			return ErrSpaceInvalid
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "attachment", map[string]any{"names": names, "added": true})
	})
}

func (db *Database) DetachSpaceTaskFile(ctx context.Context, userID, spaceID, taskID, attachmentID string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, access *memberAccess, actor taskActor, creator string) error {
		var uploader, name string
		err := tx.QueryRowContext(ctx, `SELECT uploader_user_id,display_name FROM space_message_attachments
			WHERE id=$1 AND space_id=$2 AND task_id=$3 AND lifecycle_state='ready' FOR UPDATE`, attachmentID, spaceID, taskID).Scan(&uploader, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if uploader != userID && !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET task_id=NULL WHERE id=$1`, attachmentID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, unsentAttachmentQuery+` AND a.id=$2 FOR UPDATE OF a`, spaceID, attachmentID)
		if err != nil {
			return err
		}
		if err := releaseMessageAttachmentsTx(ctx, tx, spaceID, rows); err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "attachment", map[string]any{"names": []string{name}, "added": false})
	})
}

func taskFamilyTx(ctx context.Context, tx *sql.Tx, taskID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE down(id,depth) AS (
			SELECT $1::text,0 UNION ALL SELECT t.id,d.depth+1 FROM space_tasks t JOIN down d ON t.parent_task_id=d.id WHERE d.depth<64)
		SELECT id FROM down ORDER BY depth,id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (db *Database) MoveSpaceTask(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskMoveInput) (*SpaceTask, error) {
	target := strings.TrimSpace(input.ProjectID)
	if target == "" || (input.Status != "" && !taskStatuses[input.Status]) {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceTask
	moved := []*SpaceTask{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		actor, err := taskActorFor(ctx, tx, userID, spaceID, input.AsAgent)
		if err != nil {
			return err
		}
		var fromProject, fromKey, status, parent string
		var number int64
		err = tx.QueryRowContext(ctx, `SELECT t.project_id,p.key,t.number,t.status,COALESCE(t.parent_task_id,'') FROM space_tasks t
			JOIN space_projects p ON p.id=t.project_id WHERE t.space_id=$1 AND t.id=$2 FOR UPDATE OF t`, spaceID, taskID).Scan(&fromProject, &fromKey, &number, &status, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if target == fromProject {
			return ErrSpaceInvalid
		}
		if err := requireProjectVisibleTx(ctx, tx, access, userID, target); err != nil {
			return err
		}
		var toName string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM space_projects WHERE space_id=$1 AND id=$2 AND archived_at IS NULL FOR UPDATE`, spaceID, target).Scan(&toName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if input.Status != "" {
			status = input.Status
		}
		family, err := taskFamilyTx(ctx, tx, taskID)
		if err != nil {
			return err
		}
		for i, id := range family {
			var next int64
			if err := tx.QueryRowContext(ctx, `UPDATE space_projects SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, target).Scan(&next); err != nil {
				return err
			}
			var itemStatus string
			var itemNumber int64
			if err := tx.QueryRowContext(ctx, `SELECT status,number FROM space_tasks WHERE id=$1`, id).Scan(&itemStatus, &itemNumber); err != nil {
				return err
			}
			if i == 0 {
				itemStatus = status
			}
			rank, err := taskRankLastTx(ctx, tx, target, itemStatus)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET project_id=$2,number=$3,status=$4,rank=$5,
				parent_task_id=CASE WHEN id=$6 THEN NULL ELSE parent_task_id END,
				column_id=(SELECT c.id FROM space_project_columns c WHERE c.project_id=$2 AND c.kind=$4 ORDER BY c.position,c.id LIMIT 1),
				completed_at=CASE WHEN $7 THEN COALESCE(completed_at,now()) END,revision=revision+1,updated_at=now() WHERE id=$1`,
				id, target, next, itemStatus, rank, taskID, taskClosed(itemStatus)); err != nil {
				return err
			}
			if err := recordTaskActivityTx(ctx, tx, spaceID, id, actor, "moved", map[string]any{"from": fromKey + "-" + strconv.FormatInt(itemNumber, 10), "to_project": toName}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_pull_requests WHERE task_id=ANY($1)`, pq.Array(family)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_field_values WHERE task_id=ANY($1)`, pq.Array(family)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_issues WHERE task_id=ANY($1)`, pq.Array(family)); err != nil {
			return err
		}
		if err := fillRequiredFieldsTx(ctx, tx, target, family); err != nil {
			return err
		}
		if err := unassignOutsidersTx(ctx, tx, spaceID, target, actor); err != nil {
			return err
		}
		for _, id := range family {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "task.removed", id, map[string]any{"task_id": id, "project_id": fromProject}); err != nil {
				return err
			}
		}
		for _, id := range family {
			item, err := spaceTaskTx(ctx, tx, access, userID, spaceID, id)
			if err != nil {
				return err
			}
			moved = append(moved, item)
			if err := recordTaskEventTx(ctx, tx, spaceID, userID, "task.updated", item); err != nil {
				return err
			}
		}
		out = moved[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DuplicateSpaceTask(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskDuplicateInput) (*SpaceTask, error) {
	var out *SpaceTask
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		actor, err := taskActorFor(ctx, tx, userID, spaceID, input.AsAgent)
		if err != nil {
			return err
		}
		if err := requireSpaceTaskRoomTx(ctx, tx, spaceID); err != nil {
			return err
		}
		source, err := spaceTaskTx(ctx, tx, access, userID, spaceID, taskID)
		if err != nil {
			return err
		}
		title := input.Title
		if strings.TrimSpace(title) == "" {
			title = source.Title + " (copy)"
			if utf8.RuneCountInString(title) > 240 {
				title = source.Title
			}
		}
		if title, err = normalizeTaskTitle(title); err != nil {
			return err
		}
		var number int64
		if err := tx.QueryRowContext(ctx, `UPDATE space_projects SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, source.ProjectID).Scan(&number); err != nil {
			return err
		}
		rank, err := taskRankAfterTx(ctx, tx, source.ProjectID, source.Status, source.ID, "")
		if err != nil {
			return err
		}
		id := "space_task_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,project_id,number,title,description,status,priority,rank,
				assignee_user_id,assignee_agent_id,start_on,due_on,parent_task_id,created_by_user_id,created_by_agent_id,completed_at,column_id)
			SELECT $1,space_id,project_id,$2,$3,description,status,priority,$4,assignee_user_id,assignee_agent_id,start_on,due_on,parent_task_id,$5,$6,
				CASE WHEN status IN ('done','canceled') THEN now() END,column_id FROM space_tasks WHERE id=$7`,
			id, number, title, rank, userID, actor.agentID, taskID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id) SELECT space_id,$1,label_id FROM space_task_label_links WHERE task_id=$2`, id, taskID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value) SELECT space_id,$1,field_id,value FROM space_task_field_values WHERE task_id=$2`, id, taskID); err != nil {
			return err
		}
		if err := fillRequiredFieldsTx(ctx, tx, source.ProjectID, []string{id}); err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, id, actor, "created", map[string]any{"copied_from": source.Key}); err != nil {
			return err
		}
		if out, err = spaceTaskTx(ctx, tx, access, userID, spaceID, id); err != nil {
			return err
		}
		return recordTaskEventTx(ctx, tx, spaceID, userID, "task.created", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func taskActorUser(actor taskActor) any {
	if actor.userID == "" {
		return nil
	}
	return actor.userID
}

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
	ActorAgent  string           `json:"actor_agent_id,omitempty"`
	ActorGitHub string           `json:"actor_github,omitempty"`
	Data        json.RawMessage  `json:"data,omitempty"`
	Body        string           `json:"body,omitempty"`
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
				SELECT 'a'||a.id::text,a.kind,`+taskSummaryColumns+`,COALESCE(a.actor_user_id,''),a.actor_agent_id,a.actor_github,a.data::text,'',a.created_at
				FROM space_task_activity a JOIN space_tasks t ON t.id=a.task_id JOIN space_projects p ON p.id=t.project_id
				WHERE a.space_id=$1 AND a.created_at>now()-interval '30 days' AND t.archived_at IS NULL AND NOT (t.project_id=ANY($5))
				  AND (NOT $2 OR (t.assignee_user_id=$3 AND COALESCE(a.actor_user_id,'')<>$3))
				UNION ALL
				SELECT 'c'||c.id,'comment',`+taskSummaryColumns+`,COALESCE(c.author_user_id,''),c.author_agent_id,'','{}',left(c.body,500),c.created_at
				FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id JOIN space_projects p ON p.id=t.project_id
				WHERE c.space_id=$1 AND c.created_at>now()-interval '30 days' AND t.archived_at IS NULL AND NOT (t.project_id=ANY($5))
				  AND (NOT $2 OR (COALESCE(c.author_user_id,'')<>$3 AND (t.assignee_user_id=$3 OR ($4<>'' AND c.body ILIKE $4))))
			) feed ORDER BY 16 DESC LIMIT 100`, spaceID, mine, userID, pattern, pq.Array(hiddenList(hidden)))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskFeedItem
			var data string
			var number int64
			if err := rows.Scan(&item.ID, &item.Kind, &item.Task.ID, &item.Task.Key, &number, &item.Task.Title, &item.Task.Status, &item.Task.Priority,
				&item.Task.AssigneeUserID, &item.Task.AssigneeAgentID, &item.ActorUserID, &item.ActorAgent, &item.ActorGitHub, &data, &item.Body, &item.CreatedAt); err != nil {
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
