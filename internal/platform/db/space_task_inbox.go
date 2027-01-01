package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

// SpaceTaskInboxItem is the newest news about one task or one project for one person.
type SpaceTaskInboxItem struct {
	ID           string            `json:"id"`
	SpaceID      string            `json:"space_id"`
	Kind         string            `json:"kind"`
	Task         *SpaceTaskSummary `json:"task,omitempty"`
	ProjectID    string            `json:"project_id,omitempty"`
	ActorUserID  string            `json:"actor_user_id,omitempty"`
	Data         json.RawMessage   `json:"data"`
	News         int               `json:"news"`
	At           time.Time         `json:"at"`
	ReadAt       *time.Time        `json:"read_at,omitempty"`
	SnoozedUntil *time.Time        `json:"snoozed_until,omitempty"`
}

type SpaceTaskInboxInput struct {
	Read *bool `json:"read"`
	// SnoozedUntil takes an item away until then. Null brings it back.
	SnoozedUntil json.RawMessage `json:"snoozed_until"`
}

const maxInboxItems = 500

func excerpt(body string) string {
	words := strings.Join(strings.Fields(body), " ")
	if utf8.RuneCountInString(words) <= 200 {
		return words
	}
	return string([]rune(words)[:200])
}

// subscribeTx makes someone hear of a task, unless they chose not to before.
func subscribeTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, users ...string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO space_task_subscriptions(task_id,user_id,space_id) SELECT $1,u,$2 FROM unnest($3::text[]) u WHERE u<>''
		ON CONFLICT(task_id,user_id) DO NOTHING`, taskID, spaceID, pq.Array(users))
	return err
}

func taskSubscribersTx(ctx context.Context, tx *sql.Tx, taskID string) ([]string, error) {
	return idsTx(ctx, tx, `SELECT user_id FROM space_task_subscriptions WHERE task_id=$1 AND subscribed ORDER BY user_id`, taskID)
}

func inboxChangedTx(ctx context.Context, tx *sql.Tx, spaceID string, users []string) error {
	for _, user := range users {
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, user, "task_inbox.changed", user, map[string]any{"user_id": user}); err != nil {
			return err
		}
	}
	return nil
}

// inboxQuiet holds when small news comes on top of something unread that matters more, which then stays what is shown.
const inboxQuiet = `(space_task_inbox.read_at IS NULL AND space_task_inbox.deleted_at IS NULL AND space_task_inbox.kind IN ('mention','assigned','comment','project_lead')
	AND EXCLUDED.kind IN ('status','reaction','due'))`

const inboxNewest = `DO UPDATE SET kind=CASE WHEN ` + inboxQuiet + ` THEN space_task_inbox.kind ELSE EXCLUDED.kind END,
	actor_user_id=CASE WHEN ` + inboxQuiet + ` THEN space_task_inbox.actor_user_id ELSE EXCLUDED.actor_user_id END,
	data=CASE WHEN ` + inboxQuiet + ` THEN space_task_inbox.data ELSE EXCLUDED.data END,at=now(),
	news=CASE WHEN space_task_inbox.read_at IS NULL AND space_task_inbox.deleted_at IS NULL THEN LEAST(space_task_inbox.news+1,999) ELSE 1 END,
	read_at=NULL,snoozed_until=NULL,deleted_at=NULL RETURNING user_id`

func inboxData(data map[string]any) []byte {
	if data == nil {
		return []byte("{}")
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

// tellTaskInboxTx puts news of a task in these people's inboxes. Nobody hears of what they did themselves, or of a task
// they don't see.
func tellTaskInboxTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID, kind string, data map[string]any, users []string) error {
	if len(users) == 0 {
		return nil
	}
	told, err := idsTx(ctx, tx, `INSERT INTO space_task_inbox(id,user_id,space_id,task_id,kind,actor_user_id,data)
		SELECT 'task_inbox_'||gen_random_uuid(),u,$1,$2,$3,NULLIF($4,''),$5 FROM (SELECT DISTINCT unnest($6::text[]) AS u) people
		WHERE u<>$4 AND permit_sees(u,'team',(SELECT team_id FROM space_tasks WHERE id=$2))
		ON CONFLICT(user_id,task_id) WHERE task_id IS NOT NULL `+inboxNewest, spaceID, taskID, kind, actorID, inboxData(data), pq.Array(users))
	if err != nil {
		return err
	}
	return inboxChangedTx(ctx, tx, spaceID, told)
}

func tellProjectInboxTx(ctx context.Context, tx *sql.Tx, spaceID, projectID, actorID, kind string, data map[string]any, users []string) error {
	if len(users) == 0 {
		return nil
	}
	told, err := idsTx(ctx, tx, `INSERT INTO space_task_inbox(id,user_id,space_id,project_id,kind,actor_user_id,data)
		SELECT 'task_inbox_'||gen_random_uuid(),u,$1,$2,$3,NULLIF($4,''),$5 FROM (SELECT DISTINCT unnest($6::text[]) AS u) people
		WHERE u<>$4 AND permit_sees(u,'project',$2)
		ON CONFLICT(user_id,project_id) WHERE project_id IS NOT NULL `+inboxNewest, spaceID, projectID, kind, actorID, inboxData(data), pq.Array(users))
	if err != nil {
		return err
	}
	return inboxChangedTx(ctx, tx, spaceID, told)
}

// tellMentionedTx tells the people whom some words name, and makes them hear of the task from then on.
func tellMentionedTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID, body string, data map[string]any) ([]string, error) {
	names := mentionedNames(body)
	if len(names) == 0 {
		return nil, nil
	}
	named, err := idsTx(ctx, tx, `SELECT u.id FROM space_members m JOIN users u ON u.id=m.user_id
		WHERE m.space_id=$1 AND lower(u.username)=ANY($2) AND u.id<>$3 AND permit_sees(u.id,'team',(SELECT team_id FROM space_tasks WHERE id=$4))`,
		spaceID, pq.Array(names), actorID, taskID)
	if err != nil || len(named) == 0 {
		return nil, err
	}
	if err := subscribeTx(ctx, tx, spaceID, taskID, named...); err != nil {
		return nil, err
	}
	return named, tellTaskInboxTx(ctx, tx, spaceID, taskID, actorID, "mention", data, named)
}

// tellSubscribersTx tells everyone who hears of a task, apart from those who were told already.
func tellSubscribersTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID, kind string, data map[string]any, told []string) error {
	people, err := taskSubscribersTx(ctx, tx, taskID)
	if err != nil {
		return err
	}
	rest := []string{}
	for _, id := range people {
		if !slices.Contains(told, id) {
			rest = append(rest, id)
		}
	}
	return tellTaskInboxTx(ctx, tx, spaceID, taskID, actorID, kind, data, rest)
}

// tellNewlyNamedTx tells the people a description names who weren't named in it before.
func tellNewlyNamedTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID, before, after string) error {
	known := mentionedNames(before)
	added := []string{}
	for _, name := range mentionedNames(after) {
		if !slices.Contains(known, name) {
			added = append(added, "@"+name)
		}
	}
	if len(added) == 0 {
		return nil
	}
	_, err := tellMentionedTx(ctx, tx, spaceID, taskID, actorID, strings.Join(added, " "), map[string]any{"in": "description"})
	return err
}

func (db *Database) SpaceTaskInbox(ctx context.Context, userID, spaceID string) ([]SpaceTaskInboxItem, error) {
	items := []SpaceTaskInboxItem{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT i.id,i.space_id,i.kind,COALESCE(i.project_id,''),COALESCE(i.actor_user_id,''),i.data,i.news,i.at,i.read_at,i.snoozed_until,
				COALESCE(t.id,''),COALESCE(team.key||'-'||t.number,''),COALESCE(t.title,''),COALESCE(t.status,''),COALESCE(t.priority,''),COALESCE(t.assignee_user_id,'')
			FROM space_task_inbox i LEFT JOIN space_tasks t ON t.id=i.task_id LEFT JOIN space_teams team ON team.id=t.team_id
			WHERE i.user_id=$1 AND i.space_id=$2 AND i.deleted_at IS NULL AND (i.task_id IS NULL OR permit_sees($1,'team',t.team_id)) AND (i.project_id IS NULL OR permit_sees($1,'project',i.project_id))
			ORDER BY i.at DESC,i.id LIMIT $3`, userID, spaceID, maxInboxItems)
		if err != nil {
			return err
		}
		defer rows.Close()
		taskIDs, projectIDs := []string{}, []string{}
		for rows.Next() {
			var item SpaceTaskInboxItem
			var task SpaceTaskSummary
			var data []byte
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.Kind, &item.ProjectID, &item.ActorUserID, &data, &item.News, &item.At, &item.ReadAt, &item.SnoozedUntil,
				&task.ID, &task.Key, &task.Title, &task.Status, &task.Priority, &task.AssigneeUserID); err != nil {
				return err
			}
			item.Data = json.RawMessage(data)
			if task.ID != "" {
				item.Task = &task
				taskIDs = append(taskIDs, task.ID)
			}
			projectIDs = append(projectIDs, item.ProjectID)
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		return noteRunTaskPlacesTx(ctx, tx, spaceID, nil, taskIDs, projectIDs)
	})
	return items, err
}

func parseSnooze(raw json.RawMessage) (*time.Time, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var until time.Time
	if err := json.Unmarshal(raw, &until); err != nil || until.After(time.Now().AddDate(5, 0, 0)) {
		return nil, ErrSpaceInvalid
	}
	return &until, nil
}

func (db *Database) UpdateSpaceTaskInboxItem(ctx context.Context, userID, spaceID, itemID string, input SpaceTaskInboxInput) error {
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		found := false
		change := func(query string, args ...any) error {
			res, err := tx.ExecContext(ctx, `UPDATE space_task_inbox SET `+query+` WHERE id=$1 AND user_id=$2 AND space_id=$3 AND deleted_at IS NULL`,
				append([]any{itemID, userID, spaceID}, args...)...)
			if err != nil {
				return err
			}
			count, _ := res.RowsAffected()
			found = found || count == 1
			return nil
		}
		if input.Read != nil {
			if err := change(`read_at=CASE WHEN $4 THEN COALESCE(read_at,now()) END`, *input.Read); err != nil {
				return err
			}
		}
		if input.SnoozedUntil != nil {
			until, err := parseSnooze(input.SnoozedUntil)
			if err != nil {
				return err
			}
			// It comes back as something new.
			if err := change(`snoozed_until=$4,read_at=NULL`, until); err != nil {
				return err
			}
		}
		if !found {
			return ErrSpaceNotFound
		}
		return nil
	})
}

func (db *Database) inboxTx(ctx context.Context, userID, spaceID string, change func(tx *sql.Tx) error) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		return inboxChangedTx(ctx, tx, spaceID, []string{userID})
	})
}

// DeleteSpaceTaskInboxItem takes an item out of the inbox. The row stays until there is news of the same thing, so that
// the person can take it back.
func (db *Database) DeleteSpaceTaskInboxItem(ctx context.Context, userID, spaceID, itemID string) error {
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_task_inbox SET deleted_at=now() WHERE user_id=$1 AND space_id=$2 AND id=$3 AND deleted_at IS NULL`,
			userID, spaceID, itemID)
		return err
	})
}

// ClearSpaceTaskInbox deletes what was read, or everything. What waits for a later time stays either way.
func (db *Database) ClearSpaceTaskInbox(ctx context.Context, userID, spaceID string, everything bool) error {
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_task_inbox SET deleted_at=now() WHERE user_id=$1 AND space_id=$2 AND deleted_at IS NULL
			AND ($3 OR read_at IS NOT NULL) AND (snoozed_until IS NULL OR snoozed_until<=now())`, userID, spaceID, everything)
		return err
	})
}

// RestoreSpaceTaskInbox puts back what someone deleted from their own inbox.
func (db *Database) RestoreSpaceTaskInbox(ctx context.Context, userID, spaceID string, ids []string) error {
	if len(ids) == 0 || len(ids) > maxInboxItems {
		return ErrSpaceInvalid
	}
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_task_inbox SET deleted_at=NULL WHERE user_id=$1 AND space_id=$2 AND id=ANY($3)`, userID, spaceID, pq.Array(ids))
		return err
	})
}

func (db *Database) ReadSpaceTaskInbox(ctx context.Context, userID, spaceID string) error {
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_task_inbox SET read_at=now() WHERE user_id=$1 AND space_id=$2 AND read_at IS NULL AND deleted_at IS NULL
			AND (snoozed_until IS NULL OR snoozed_until<=now())`, userID, spaceID)
		return err
	})
}

// RemindOfSpaceTask puts a task in someone's own inbox at a time they picked.
func (db *Database) RemindOfSpaceTask(ctx context.Context, userID, spaceID, taskID string, until time.Time) error {
	if until.Before(time.Now().Add(-time.Minute)) || until.After(time.Now().AddDate(5, 0, 0)) {
		return ErrSpaceInvalid
	}
	return db.inboxTx(ctx, userID, spaceID, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO space_task_inbox(id,user_id,space_id,task_id,kind,actor_user_id,snoozed_until)
			VALUES('task_inbox_'||gen_random_uuid(),$1,$2,$3,'reminder',$1,$4)
			ON CONFLICT(user_id,task_id) WHERE task_id IS NOT NULL
			DO UPDATE SET kind='reminder',actor_user_id=$1,data='{}',news=1,read_at=NULL,snoozed_until=$4,deleted_at=NULL`, userID, spaceID, taskID, until)
		return err
	})
}

func (db *Database) SpaceTaskSubscriptions(ctx context.Context, userID, spaceID string) ([]string, error) {
	ids := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		ids, err = idsTx(ctx, tx, `SELECT task_id FROM space_task_subscriptions WHERE user_id=$1 AND space_id=$2 AND subscribed`, userID, spaceID)
		return err
	})
	return ids, err
}

// SubscribeToSpaceTask starts or stops someone hearing of a task. A person may add another who sees it.
func (db *Database) SubscribeToSpaceTask(ctx context.Context, userID, spaceID, taskID, memberID string, on bool) ([]string, error) {
	if memberID == "" {
		memberID = userID
	}
	var people []string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		if err := requireTeamContentMemberTx(ctx, tx, memberID, spaceID, "task", taskID); err != nil {
			if errors.Is(err, ErrSpaceNotFound) {
				return ErrSpaceInvalid
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_subscriptions(task_id,user_id,space_id,subscribed) VALUES($1,$2,$3,$4)
			ON CONFLICT(task_id,user_id) DO UPDATE SET subscribed=EXCLUDED.subscribed`, taskID, memberID, spaceID, on); err != nil {
			return err
		}
		var err error
		if people, err = taskSubscribersTx(ctx, tx, taskID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, memberID, "task_subscription.changed", memberID, map[string]any{"user_id": memberID, "task_id": taskID, "subscribed": on})
		return err
	})
	return people, err
}

// TellDueTasks tells each person once of a task of theirs that is due, on the morning of that day.
func (db *Database) TellDueTasks(ctx context.Context, now time.Time) (int, error) {
	told := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `UPDATE space_tasks task SET due_told_on=task.due_on
			FROM space_tasks due LEFT JOIN owner_calendar_settings c ON c.owner_user_id=due.assignee_user_id
			LEFT JOIN pg_timezone_names zone ON zone.name=c.timezone
			WHERE task.id=due.id AND due.due_on IS NOT NULL AND due.assignee_user_id IS NOT NULL AND due.archived_at IS NULL AND due.completed_at IS NULL
				AND due.due_told_on IS DISTINCT FROM due.due_on
				AND due.due_on<=(($1::timestamptz AT TIME ZONE COALESCE(zone.name,'UTC'))-make_interval(hours => $2))::date
			RETURNING task.space_id,task.id,task.assignee_user_id,to_char(task.due_on,'YYYY-MM-DD')`, now, dueFromHour)
		if err != nil {
			return err
		}
		type due struct{ space, task, user, day string }
		found := []due{}
		for rows.Next() {
			var item due
			if err := rows.Scan(&item.space, &item.task, &item.user, &item.day); err != nil {
				rows.Close()
				return err
			}
			found = append(found, item)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, item := range found {
			if err := tellTaskInboxTx(ctx, tx, item.space, item.task, "", "due", map[string]any{"due_on": item.day}, []string{item.user}); err != nil {
				return err
			}
		}
		told = len(found)
		return nil
	})
	return told, err
}
