package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceTaskSummary struct {
	ID             string `json:"id"`
	Key            string `json:"key"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	Priority       string `json:"priority"`
	AssigneeUserID string `json:"assignee_user_id,omitempty"`
}

type SpaceTaskRelation struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Direction string           `json:"direction"`
	Task      SpaceTaskSummary `json:"task"`
	CreatedAt time.Time        `json:"created_at"`
}

type SpaceTaskLink struct {
	ID              string    `json:"id"`
	URL             string    `json:"url"`
	Title           string    `json:"title"`
	CreatedByUserID string    `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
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
	TaskID string `json:"task_id"`
	Kind   string `json:"kind"`
}

type SpaceTaskLinkInput struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

type SpaceTaskAttachInput struct {
	AttachmentIDs []string `json:"attachment_ids"`
}

type SpaceTaskMoveInput struct {
	TeamID string `json:"team_id"`
	Status string `json:"status"`
}

type SpaceTaskDuplicateInput struct {
	Title string `json:"title"`
}

const maxTaskRelations = 200
const maxTaskLinks = 100
const maxTaskAttachments = 100

const taskSummaryColumns = `t.id,team.key,t.number,t.title,t.status,t.priority,COALESCE(t.assignee_user_id,'')`

func scanTaskSummary(row interface{ Scan(...any) error }, out *SpaceTaskSummary, extra ...any) error {
	var number int64
	if err := row.Scan(append([]any{&out.ID, &out.Key, &number, &out.Title, &out.Status, &out.Priority, &out.AssigneeUserID}, extra...)...); err != nil {
		return err
	}
	out.Key = out.Key + "-" + strconv.FormatInt(number, 10)
	return nil
}

func spaceTaskExtrasTx(ctx context.Context, tx *sql.Tx, userID, spaceID, taskID string, out *SpaceTaskDetail) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskSummaryColumns+`,r.id,r.kind,CASE WHEN r.source_task_id=$2 THEN 'out' ELSE 'in' END,r.created_at
		FROM space_task_relations r
		JOIN space_tasks t ON t.id=CASE WHEN r.source_task_id=$2 THEN r.target_task_id ELSE r.source_task_id END
		JOIN space_teams team ON team.id=t.team_id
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
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return err
	}
	links, err := tx.QueryContext(ctx, `SELECT id,url,title,COALESCE(created_by_user_id,''),created_at
		FROM space_task_links WHERE task_id=$1 ORDER BY created_at,id LIMIT $2`, taskID, maxTaskLinks)
	if err != nil {
		return err
	}
	for links.Next() {
		var item SpaceTaskLink
		if err := links.Scan(&item.ID, &item.URL, &item.Title, &item.CreatedByUserID, &item.CreatedAt); err != nil {
			links.Close()
			return err
		}
		out.Links = append(out.Links, item)
	}
	if err := cmp.Or(links.Err(), links.Close()); err != nil {
		return err
	}
	files, err := tx.QueryContext(ctx, `SELECT a.id,a.display_name,COALESCE(b.server_detected_mime_type,''),b.byte_size,a.uploader_user_id,a.created_at
		FROM space_message_attachments a JOIN library_blobs b ON b.id=a.blob_id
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
	if err := cmp.Or(files.Err(), files.Close()); err != nil {
		return err
	}
	ancestors, err := tx.QueryContext(ctx, `WITH RECURSIVE up(id,depth) AS (
			SELECT parent_task_id,1 FROM space_tasks WHERE id=$1 AND parent_task_id IS NOT NULL
			UNION ALL SELECT s.parent_task_id,u.depth+1 FROM space_tasks s JOIN up u ON s.id=u.id WHERE s.parent_task_id IS NOT NULL AND u.depth<64)
		SELECT `+taskSummaryColumns+` FROM up JOIN space_tasks t ON t.id=up.id JOIN space_teams team ON team.id=t.team_id
			WHERE permit_sees($2,'team',t.team_id) ORDER BY up.depth DESC`, taskID, userID)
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

func (db *Database) touchSpaceTask(ctx context.Context, userID, spaceID, taskID string,
	change func(tx *sql.Tx, access *memberAccess, actorID string, creator string) error) (*SpaceTask, error) {
	var out *SpaceTask
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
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
		if err := change(tx, access, userID, creator); err != nil {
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
	err := tx.QueryRowContext(ctx, `SELECT team.key,t.number FROM space_tasks t JOIN space_teams team ON team.id=t.team_id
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
	case "blocks", "related", "duplicate":
	case "blocked_by":
		kind, source, target = "blocks", target, taskID
	case "duplicated_by":
		kind, source, target = "duplicate", target, taskID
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
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, access *memberAccess, actorID string, _ string) error {
		otherTeams, err := taskTeamsTx(ctx, tx, []string{other})
		if err != nil {
			return err
		}
		if otherTeams[other] == "" {
			return ErrSpaceNotFound
		}
		if err := requireTeamVisibleTx(ctx, tx, userID, otherTeams[other]); err != nil {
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
		_, err = tx.ExecContext(ctx, `INSERT INTO space_task_relations(id,space_id,source_task_id,target_task_id,kind,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6)`, "space_task_relation_"+uuid.NewString(), spaceID, source, target, kind, actorID)
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return ErrSpaceConflict
		}
		if err != nil {
			return err
		}
		if kind == "blocks" {
			if err := tellOfTaskTx(ctx, tx, spaceID, actorID, other); err != nil {
				return err
			}
		}
		if kind == "duplicate" {
			if err := closeDuplicateTx(ctx, tx, access, spaceID, source, taskID, actorID); err != nil {
				return err
			}
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "relation", map[string]any{"kind": input.Kind, "task": key, "added": true})
	})
}

// closeDuplicateTx cancels a task that says what another one already does. The task being changed is told of by its caller.
func closeDuplicateTx(ctx context.Context, tx *sql.Tx, access *memberAccess, spaceID, duplicateID, taskID, actorID string) error {
	canceled := "canceled"
	if err := applySpaceTaskInputTx(ctx, tx, spaceID, duplicateID, actorID, SpaceTaskInput{Status: &canceled}, true); err != nil || duplicateID == taskID {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET revision=revision+1,updated_at=now() WHERE id=$1`, duplicateID); err != nil {
		return err
	}
	closed, err := spaceTaskTx(ctx, tx, access, actorID, spaceID, duplicateID)
	if err != nil {
		return err
	}
	return recordTaskEventTx(ctx, tx, spaceID, actorID, "task.updated", closed)
}

func (db *Database) RemoveSpaceTaskRelation(ctx context.Context, userID, spaceID, taskID, relationID string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, _ *memberAccess, actorID string, _ string) error {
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
			switch kind {
			case "blocks":
				shown = "blocked_by"
			case "duplicate":
				shown = "duplicated_by"
			}
		}
		key, err := taskKeyTx(ctx, tx, spaceID, other)
		if err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "relation", map[string]any{"kind": shown, "task": key, "added": false}); err != nil || kind != "blocks" {
			return err
		}
		return tellOfTaskTx(ctx, tx, spaceID, actorID, other)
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
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, _ *memberAccess, actorID string, _ string) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_links WHERE task_id=$1`, taskID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTaskLinks {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_links(id,space_id,task_id,url,title,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6)`, "space_task_link_"+uuid.NewString(), spaceID, taskID, link, title, actorID); err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "link", map[string]any{"url": link, "title": title, "added": true})
	})
}

func (db *Database) RemoveSpaceTaskLink(ctx context.Context, userID, spaceID, taskID, linkID string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, _ *memberAccess, actorID string, _ string) error {
		var link, title string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_task_links WHERE id=$1 AND task_id=$2 RETURNING url,title`, linkID, taskID).Scan(&link, &title)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "link", map[string]any{"url": link, "title": title, "added": false})
	})
}

func (db *Database) AttachSpaceTaskFiles(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskAttachInput) (*SpaceTask, error) {
	if len(input.AttachmentIDs) == 0 || len(input.AttachmentIDs) > maxTaskAttachments {
		return nil, ErrSpaceInvalid
	}
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, _ *memberAccess, actorID string, _ string) error {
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
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(names) != len(input.AttachmentIDs) {
			return ErrSpaceInvalid
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "attachment", map[string]any{"names": names, "added": true})
	})
}

func (db *Database) DetachSpaceTaskFile(ctx context.Context, userID, spaceID, taskID, attachmentID string) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, func(tx *sql.Tx, access *memberAccess, actorID string, creator string) error {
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
		if err := releaseMessageAttachmentsTx(ctx, tx, rows); err != nil {
			return err
		}
		return recordTaskActivityTx(ctx, tx, spaceID, taskID, actorID, "attachment", map[string]any{"names": []string{name}, "added": false})
	})
}
