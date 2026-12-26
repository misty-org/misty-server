package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	"sort"
	"strconv"
	"time"
)

type taskRecurrence struct {
	Frequency string `json:"frequency"`
	Interval  int    `json:"interval"`
	Weekdays  []int  `json:"weekdays,omitempty"`
	TimeZone  string `json:"time_zone,omitempty"`
}

func parseRecurrence(raw json.RawMessage) (*taskRecurrence, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var rule taskRecurrence
	if err := json.Unmarshal(raw, &rule); err != nil {
		return nil, ErrSpaceInvalid
	}
	switch rule.Frequency {
	case "daily", "weekly", "monthly", "yearly":
	default:
		return nil, ErrSpaceInvalid
	}
	if rule.Interval < 1 || rule.Interval > 99 {
		return nil, ErrSpaceInvalid
	}
	seen := map[int]bool{}
	for _, day := range rule.Weekdays {
		if day < 0 || day > 6 || seen[day] || rule.Frequency != "weekly" {
			return nil, ErrSpaceInvalid
		}
		seen[day] = true
	}
	sort.Ints(rule.Weekdays)
	if rule.TimeZone != "" {
		if _, err := time.LoadLocation(rule.TimeZone); err != nil {
			return nil, ErrSpaceInvalid
		}
	}
	return &rule, nil
}

func applyTaskRecurrenceTx(ctx context.Context, tx *sql.Tx, taskID string, raw json.RawMessage, note func(string, map[string]any) error) error {
	rule, err := parseRecurrence(raw)
	if err != nil {
		return err
	}
	var value any
	if rule != nil {
		encoded, _ := json.Marshal(rule)
		value = string(encoded)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET recurrence=$2::jsonb WHERE id=$1`, taskID, value); err != nil {
		return err
	}
	return note("recurrence", map[string]any{"on": rule != nil})
}

func addMonthsClamped(day time.Time, months int) time.Time {
	first := time.Date(day.Year(), day.Month()+time.Month(months), 1, 0, 0, 0, 0, day.Location())
	last := first.AddDate(0, 1, -1).Day()
	date := day.Day()
	if date > last {
		date = last
	}
	return time.Date(first.Year(), first.Month(), date, 0, 0, 0, 0, day.Location())
}

func nextOccurrence(rule taskRecurrence, from time.Time) time.Time {
	switch rule.Frequency {
	case "daily":
		return from.AddDate(0, 0, rule.Interval)
	case "weekly":
		if len(rule.Weekdays) == 0 {
			return from.AddDate(0, 0, 7*rule.Interval)
		}
		monday := (int(from.Weekday()) + 6) % 7
		later, first := 7, 7
		for _, day := range rule.Weekdays {
			place := (day + 6) % 7
			if place > monday && place < later {
				later = place
			}
			if place < first {
				first = place
			}
		}
		if later < 7 {
			return from.AddDate(0, 0, later-monday)
		}
		return from.AddDate(0, 0, 7*rule.Interval-monday+first)
	case "monthly":
		return addMonthsClamped(from, rule.Interval)
	default:
		return addMonthsClamped(from, 12*rule.Interval)
	}
}

func repeatTaskTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actorID string) error {
	var raw []byte
	var teamID, startOn, dueOn, key string
	var number int64
	err := tx.QueryRowContext(ctx, `SELECT t.recurrence,t.team_id,COALESCE(to_char(t.start_on,'YYYY-MM-DD'),''),COALESCE(to_char(t.due_on,'YYYY-MM-DD'),''),team.key,t.number
		FROM space_tasks t JOIN space_teams team ON team.id=t.team_id WHERE t.id=$1`, taskID).Scan(&raw, &teamID, &startOn, &dueOn, &key, &number)
	if err != nil {
		return err
	}
	rule, err := parseRecurrence(raw)
	if err != nil || rule == nil {
		return nil
	}
	location := time.UTC
	if rule.TimeZone != "" {
		if loaded, err := time.LoadLocation(rule.TimeZone); err == nil {
			location = loaded
		}
	}
	now := time.Now().In(location)
	base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	anchor := dueOn
	if anchor == "" {
		anchor = startOn
	}
	if anchor != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", anchor, location); err == nil {
			base = parsed
		}
	}
	next := nextOccurrence(*rule, base)
	shift := int(next.Sub(base).Hours()/24 + 0.5)
	moveDay := func(day string) string {
		if day == "" {
			return ""
		}
		parsed, err := time.ParseInLocation("2006-01-02", day, location)
		if err != nil {
			return ""
		}
		return parsed.AddDate(0, 0, shift).Format("2006-01-02")
	}
	nextStart, nextDue := moveDay(startOn), moveDay(dueOn)
	if startOn == "" && dueOn == "" {
		nextDue = next.Format("2006-01-02")
	}
	var number2 int64
	if err := tx.QueryRowContext(ctx, `UPDATE space_teams SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, teamID).Scan(&number2); err != nil {
		return err
	}
	rank, err := taskRankLastTx(ctx, tx, teamID, "todo")
	if err != nil {
		return err
	}
	id := "space_task_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,team_id,number,title,description,status,priority,rank,
			assignee_user_id,start_on,due_on,parent_task_id,created_by_user_id,recurrence,project_id,milestone_id,estimate,column_id)
		SELECT $1,space_id,team_id,$2,title,description,'todo',priority,$3,assignee_user_id,NULLIF($4,'')::date,NULLIF($5,'')::date,parent_task_id,
			created_by_user_id,recurrence,project_id,milestone_id,estimate,
			(SELECT c.id FROM space_team_columns c WHERE c.team_id=space_tasks.team_id AND c.kind='todo' ORDER BY c.position,c.id LIMIT 1)
		FROM space_tasks WHERE id=$6`, id, number2, rank, nextStart, nextDue, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id) SELECT space_id,$1,label_id FROM space_task_label_links WHERE task_id=$2`, id, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value) SELECT space_id,$1,field_id,value FROM space_task_field_values WHERE task_id=$2`, id, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_subscriptions(task_id,user_id,space_id,subscribed)
		SELECT $1,user_id,space_id,subscribed FROM space_task_subscriptions WHERE task_id=$2`, id, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET recurrence=NULL WHERE id=$1`, taskID); err != nil {
		return err
	}
	if err := fillRequiredFieldsTx(ctx, tx, teamID, []string{id}); err != nil {
		return err
	}
	if err := recordTaskActivityTx(ctx, tx, spaceID, id, actorID, "created", map[string]any{"repeats": key + "-" + strconv.FormatInt(number, 10)}); err != nil {
		return err
	}
	made, err := spaceTaskTx(ctx, tx, &memberAccess{}, actorID, spaceID, id)
	if err != nil {
		return err
	}
	return recordTaskEventTx(ctx, tx, spaceID, actorID, "task.created", made)
}
