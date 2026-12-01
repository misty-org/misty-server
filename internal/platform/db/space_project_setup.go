package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceProjectColumn struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Position int    `json:"position"`
}

type SpaceProjectField struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Options       []string `json:"options"`
	HiddenOptions []string `json:"hidden_options"`
	Required      bool     `json:"required"`
	DefaultValue  string   `json:"default_value"`
	Position      int      `json:"position"`
}

type SpaceProjectRule struct {
	Event    string `json:"event"`
	ColumnID string `json:"column_id"`
}

type SpaceProjectSetup struct {
	ProjectID       string               `json:"project_id"`
	Icon            string               `json:"icon"`
	IncludeSubtasks bool                 `json:"include_subtasks"`
	IssueSync       bool                 `json:"issue_sync"`
	IssueSyncSince  *time.Time           `json:"issue_sync_since,omitempty"`
	Access          string               `json:"access"`
	Members         []string             `json:"members"`
	Columns         []SpaceProjectColumn `json:"columns"`
	Fields          []SpaceProjectField  `json:"fields"`
	Rules           []SpaceProjectRule   `json:"rules"`
}

type SpaceProjectColumnInput struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type SpaceProjectFieldInput struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Options       []string `json:"options"`
	HiddenOptions []string `json:"hidden_options"`
	Required      bool     `json:"required"`
	DefaultValue  string   `json:"default_value"`
}

type SpaceProjectSetupInput struct {
	Icon            *string                    `json:"icon"`
	IncludeSubtasks *bool                      `json:"include_subtasks"`
	IssueSync       *bool                      `json:"issue_sync"`
	Access          *string                    `json:"access"`
	Members         *[]string                  `json:"members"`
	Columns         *[]SpaceProjectColumnInput `json:"columns"`
	Fields          *[]SpaceProjectFieldInput  `json:"fields"`
	Rules           *[]SpaceProjectRule        `json:"rules"`
}

var columnKinds = map[string]bool{"todo": true, "in_progress": true, "in_review": true, "done": true}
var fieldKinds = map[string]bool{"text": true, "number": true, "date": true, "select": true, "multiselect": true, "checkbox": true}
var ruleEvents = map[string]bool{"pr_opened": true, "pr_merged": true}

const maxProjectColumns = 20
const maxProjectFields = 30
const maxFieldOptions = 100

func defaultProjectColumns() []SpaceProjectColumn {
	return []SpaceProjectColumn{
		{ID: "", Name: "Todo", Kind: "todo", Position: 0},
		{ID: "", Name: "In progress", Kind: "in_progress", Position: 1},
		{ID: "", Name: "In review", Kind: "in_review", Position: 2},
		{ID: "", Name: "Done", Kind: "done", Position: 3},
	}
}

func projectSetupTx(ctx context.Context, tx *sql.Tx, projectID string) (SpaceProjectSetup, error) {
	setup := SpaceProjectSetup{ProjectID: projectID, IncludeSubtasks: true, Access: ProjectAccessEveryone, Members: []string{},
		Columns: []SpaceProjectColumn{}, Fields: []SpaceProjectField{}, Rules: []SpaceProjectRule{}}
	err := tx.QueryRowContext(ctx, `SELECT icon,include_subtasks,issue_sync,issue_sync_since,access FROM space_project_setups WHERE project_id=$1`, projectID).Scan(&setup.Icon, &setup.IncludeSubtasks, &setup.IssueSync, &setup.IssueSyncSince, &setup.Access)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return setup, err
	}
	if setup.Access == ProjectAccessPicked {
		if setup.Members, err = projectMembersTx(ctx, tx, projectID); err != nil {
			return setup, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,kind,position FROM space_project_columns WHERE project_id=$1 ORDER BY position,id`, projectID)
	if err != nil {
		return setup, err
	}
	for rows.Next() {
		var column SpaceProjectColumn
		if err := rows.Scan(&column.ID, &column.Name, &column.Kind, &column.Position); err != nil {
			rows.Close()
			return setup, err
		}
		setup.Columns = append(setup.Columns, column)
	}
	if err := rows.Close(); err != nil {
		return setup, err
	}
	if len(setup.Columns) == 0 {
		setup.Columns = defaultProjectColumns()
	}
	fields, err := tx.QueryContext(ctx, `SELECT id,name,kind,options,hidden_options,required,default_value,position FROM space_project_fields
		WHERE project_id=$1 ORDER BY position,id`, projectID)
	if err != nil {
		return setup, err
	}
	for fields.Next() {
		var field SpaceProjectField
		var options, hidden []byte
		if err := fields.Scan(&field.ID, &field.Name, &field.Kind, &options, &hidden, &field.Required, &field.DefaultValue, &field.Position); err != nil {
			fields.Close()
			return setup, err
		}
		field.Options, field.HiddenOptions = []string{}, []string{}
		_ = json.Unmarshal(options, &field.Options)
		_ = json.Unmarshal(hidden, &field.HiddenOptions)
		setup.Fields = append(setup.Fields, field)
	}
	if err := fields.Close(); err != nil {
		return setup, err
	}
	rules, err := tx.QueryContext(ctx, `SELECT event,column_id FROM space_project_rules WHERE project_id=$1 ORDER BY event`, projectID)
	if err != nil {
		return setup, err
	}
	defer rules.Close()
	for rules.Next() {
		var rule SpaceProjectRule
		if err := rules.Scan(&rule.Event, &rule.ColumnID); err != nil {
			return setup, err
		}
		setup.Rules = append(setup.Rules, rule)
	}
	return setup, rules.Err()
}

func (db *Database) SpaceProjectSetups(ctx context.Context, userID, spaceID string) ([]SpaceProjectSetup, error) {
	out := []SpaceProjectSetup{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenProjectsTx(ctx, tx, access, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM space_projects WHERE space_id=$1 ORDER BY position,created_at`, spaceID)
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			if hidden[id] {
				continue
			}
			setup, err := projectSetupTx(ctx, tx, id)
			if err != nil {
				return err
			}
			out = append(out, setup)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func cleanName(raw string, most int) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" || utf8.RuneCountInString(name) > most {
		return "", ErrSpaceInvalid
	}
	return name, nil
}

func cleanOptions(raw []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, option := range raw {
		option = strings.Join(strings.Fields(option), " ")
		if option == "" || seen[option] {
			continue
		}
		if utf8.RuneCountInString(option) > 60 {
			return nil, ErrSpaceInvalid
		}
		seen[option] = true
		out = append(out, option)
	}
	if len(out) > maxFieldOptions {
		return nil, ErrSpaceInvalid
	}
	return out, nil
}

func fieldValueValid(field SpaceProjectField, value string, allowHidden bool) bool {
	if value == "" {
		return true
	}
	if utf8.RuneCountInString(value) > 2000 {
		return false
	}
	offered := func(option string) bool {
		for _, item := range field.Options {
			if item == option {
				return allowHidden || !contains(field.HiddenOptions, option)
			}
		}
		return false
	}
	switch field.Kind {
	case "number":
		_, err := strconv.ParseFloat(value, 64)
		return err == nil
	case "date":
		_, err := time.Parse("2006-01-02", value)
		return err == nil
	case "checkbox":
		return value == "true" || value == "false"
	case "select":
		return offered(value)
	case "multiselect":
		var picked []string
		if json.Unmarshal([]byte(value), &picked) != nil || len(picked) == 0 {
			return false
		}
		for _, option := range picked {
			if !offered(option) {
				return false
			}
		}
		return true
	default:
		return true
	}
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func (db *Database) UpdateSpaceProjectSetup(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectSetupInput) (*SpaceProjectSetup, error) {
	var out SpaceProjectSetup
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creator string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,'') FROM space_projects WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, projectID).Scan(&creator)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_setups(project_id,space_id) VALUES($1,$2) ON CONFLICT (project_id) DO NOTHING`, projectID, spaceID); err != nil {
			return err
		}
		if input.Icon != nil {
			icon := strings.TrimSpace(*input.Icon)
			if utf8.RuneCountInString(icon) > 40 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_setups SET icon=$2,updated_at=now() WHERE project_id=$1`, projectID, icon); err != nil {
				return err
			}
		}
		if input.IncludeSubtasks != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_setups SET include_subtasks=$2,updated_at=now() WHERE project_id=$1`, projectID, *input.IncludeSubtasks); err != nil {
				return err
			}
		}
		if input.IssueSync != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_setups SET issue_sync=$2,
				issue_sync_since=CASE WHEN $2 THEN COALESCE(issue_sync_since,now()) ELSE NULL END,updated_at=now() WHERE project_id=$1`, projectID, *input.IssueSync); err != nil {
				return err
			}
		}
		if input.Access != nil || input.Members != nil {
			var mode string
			if err := tx.QueryRowContext(ctx, `SELECT access FROM space_project_setups WHERE project_id=$1`, projectID).Scan(&mode); err != nil {
				return err
			}
			if input.Access != nil {
				mode = *input.Access
			}
			members := []string{}
			if input.Members != nil {
				members = *input.Members
			} else if members, err = projectMembersTx(ctx, tx, projectID); err != nil {
				return err
			}
			if err := replaceProjectAccessTx(ctx, tx, spaceID, projectID, userID, mode, members, taskActor{userID: userID}); err != nil {
				return err
			}
		}
		if input.Columns != nil {
			if err := replaceProjectColumnsTx(ctx, tx, spaceID, projectID, *input.Columns); err != nil {
				return err
			}
		}
		if input.Fields != nil {
			if err := replaceProjectFieldsTx(ctx, tx, spaceID, projectID, *input.Fields); err != nil {
				return err
			}
		}
		if input.Rules != nil {
			if err := replaceProjectRulesTx(ctx, tx, spaceID, projectID, *input.Rules); err != nil {
				return err
			}
		}
		if out, err = projectSetupTx(ctx, tx, projectID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "project.updated", projectID, map[string]any{"project_id": projectID, "setup": out})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func replaceProjectColumnsTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, columns []SpaceProjectColumnInput) error {
	if len(columns) == 0 || len(columns) > maxProjectColumns {
		return ErrSpaceInvalid
	}
	kinds := map[string]bool{}
	keep := []string{}
	for _, column := range columns {
		if !columnKinds[column.Kind] {
			return ErrSpaceInvalid
		}
		kinds[column.Kind] = true
		if column.ID != "" {
			keep = append(keep, column.ID)
		}
	}
	if !kinds["todo"] || !kinds["done"] {
		return ErrSpaceInvalid
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_tasks t JOIN space_project_columns c ON c.id=t.column_id
		WHERE c.project_id=$1 AND NOT (c.id=ANY($2)))`, projectID, pq.Array(keep)).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrSpaceConflict
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_columns WHERE project_id=$1 AND NOT (id=ANY($2))`, projectID, pq.Array(keep)); err != nil {
		return err
	}
	for position, column := range columns {
		name, err := cleanName(column.Name, 40)
		if err != nil {
			return err
		}
		if column.ID == "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_columns(id,space_id,project_id,name,kind,position) VALUES($1,$2,$3,$4,$5,$6)`,
				"space_column_"+uuid.NewString(), spaceID, projectID, name, column.Kind, position); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_project_columns SET name=$3,kind=$4,position=$5 WHERE project_id=$1 AND id=$2`,
			projectID, column.ID, name, column.Kind, position)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET status=$2,completed_at=CASE WHEN $3 THEN COALESCE(completed_at,now()) END,
			revision=revision+1,updated_at=now() WHERE column_id=$1 AND status<>$2`, column.ID, column.Kind, column.Kind == "done"); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_tasks t SET column_id=(SELECT c.id FROM space_project_columns c WHERE c.project_id=t.project_id AND c.kind=t.status ORDER BY c.position,c.id LIMIT 1)
		WHERE t.project_id=$1 AND t.column_id IS NULL AND t.status IN ('todo','in_progress','in_review','done')`, projectID)
	return err
}

func replaceProjectFieldsTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, fields []SpaceProjectFieldInput) error {
	if len(fields) > maxProjectFields {
		return ErrSpaceInvalid
	}
	old, err := projectSetupTx(ctx, tx, projectID)
	if err != nil {
		return err
	}
	byID := map[string]SpaceProjectField{}
	for _, field := range old.Fields {
		byID[field.ID] = field
	}
	keep := []string{}
	for _, field := range fields {
		if field.ID != "" {
			if _, known := byID[field.ID]; !known {
				return ErrSpaceInvalid
			}
			keep = append(keep, field.ID)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_fields WHERE project_id=$1 AND NOT (id=ANY($2))`, projectID, pq.Array(keep)); err != nil {
		return err
	}
	for position, input := range fields {
		name, err := cleanName(input.Name, 40)
		if err != nil {
			return err
		}
		if !fieldKinds[input.Kind] {
			return ErrSpaceInvalid
		}
		options, err := cleanOptions(input.Options)
		if err != nil {
			return err
		}
		hidden := []string{}
		for _, option := range input.HiddenOptions {
			if contains(options, option) {
				hidden = append(hidden, option)
			}
		}
		if (input.Kind == "select" || input.Kind == "multiselect") && len(options) == 0 {
			return ErrSpaceInvalid
		}
		field := SpaceProjectField{ID: input.ID, Name: name, Kind: input.Kind, Options: options, HiddenOptions: hidden, Required: input.Required, DefaultValue: strings.TrimSpace(input.DefaultValue)}
		if !fieldValueValid(field, field.DefaultValue, false) || (field.Required && field.DefaultValue == "") {
			return ErrSpaceInvalid
		}
		rawOptions, _ := json.Marshal(options)
		rawHidden, _ := json.Marshal(hidden)
		if input.ID == "" {
			field.ID = "space_field_" + uuid.NewString()
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_fields(id,space_id,project_id,name,kind,options,hidden_options,required,default_value,position)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, field.ID, spaceID, projectID, name, input.Kind, rawOptions, rawHidden, field.Required, field.DefaultValue, position); err != nil {
				return err
			}
		} else {
			before := byID[input.ID]
			if before.Kind != input.Kind && !((before.Kind == "select" || before.Kind == "multiselect") && (input.Kind == "select" || input.Kind == "multiselect")) {
				return ErrSpaceInvalid
			}
			if err := checkFieldValuesKeptTx(ctx, tx, before, field); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_project_fields SET name=$2,kind=$3,options=$4,hidden_options=$5,required=$6,default_value=$7,position=$8 WHERE id=$1`,
				field.ID, name, input.Kind, rawOptions, rawHidden, field.Required, field.DefaultValue, position); err != nil {
				return err
			}
			if before.Kind == "select" && input.Kind == "multiselect" {
				if _, err := tx.ExecContext(ctx, `UPDATE space_task_field_values SET value=json_build_array(value)::text WHERE field_id=$1`, field.ID); err != nil {
					return err
				}
			}
			if before.Kind == "multiselect" && input.Kind == "select" {
				if _, err := tx.ExecContext(ctx, `UPDATE space_task_field_values SET value=value::json->>0 WHERE field_id=$1`, field.ID); err != nil {
					return err
				}
			}
		}
		if field.Required && field.DefaultValue != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value)
				SELECT space_id,id,$2,$3 FROM space_tasks WHERE project_id=$1 ON CONFLICT (task_id,field_id) DO NOTHING`, projectID, field.ID, field.DefaultValue); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkFieldValuesKeptTx(ctx context.Context, tx *sql.Tx, before, after SpaceProjectField) error {
	if before.Kind != "select" && before.Kind != "multiselect" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT value FROM space_task_field_values WHERE field_id=$1`, before.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return err
		}
		picked := []string{value}
		if before.Kind == "multiselect" {
			picked = nil
			_ = json.Unmarshal([]byte(value), &picked)
			if after.Kind == "select" && len(picked) > 1 {
				return ErrSpaceConflict
			}
		}
		for _, option := range picked {
			if !contains(after.Options, option) {
				return ErrSpaceConflict
			}
		}
	}
	return rows.Err()
}

func replaceProjectRulesTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, rules []SpaceProjectRule) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_rules WHERE project_id=$1`, projectID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, rule := range rules {
		if !ruleEvents[rule.Event] || seen[rule.Event] {
			return ErrSpaceInvalid
		}
		seen[rule.Event] = true
		if rule.ColumnID == "" {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO space_project_rules(id,space_id,project_id,event,column_id)
			SELECT $1,$2,$3,$4,id FROM space_project_columns WHERE project_id=$3 AND id=$5`,
			"space_rule_"+uuid.NewString(), spaceID, projectID, rule.Event, rule.ColumnID)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return ErrSpaceInvalid
		}
	}
	return nil
}

func taskColumnTx(ctx context.Context, tx *sql.Tx, projectID, columnID string) (string, string, error) {
	columnID = strings.TrimSpace(columnID)
	if columnID == "" {
		return "", "", nil
	}
	var kind, name string
	err := tx.QueryRowContext(ctx, `SELECT kind,name FROM space_project_columns WHERE project_id=$1 AND id=$2`, projectID, columnID).Scan(&kind, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrSpaceInvalid
	}
	return kind, name, err
}

func pullRequestRuleTx(ctx context.Context, tx *sql.Tx, taskID string, event GitHubPullRequestEvent, state string, existed bool, oldState string) (string, string, error) {
	name := ""
	switch {
	case state == "merged" && oldState != "merged":
		var others bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_task_pull_requests WHERE task_id=$1 AND state='open' AND NOT (repo=$2 AND number=$3))`,
			taskID, event.Repo, event.Number).Scan(&others); err != nil {
			return "", "", err
		}
		if others {
			return "", "", nil
		}
		name = "pr_merged"
	case state == "open" && (!existed || oldState != "open"):
		name = "pr_opened"
	default:
		return "", "", nil
	}
	var column, kind string
	err := tx.QueryRowContext(ctx, `SELECT r.column_id,c.kind FROM space_project_rules r JOIN space_project_columns c ON c.id=r.column_id
		JOIN space_tasks t ON t.project_id=r.project_id WHERE t.id=$1 AND r.event=$2`, taskID, name).Scan(&column, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return column, kind, err
}

func applyTaskFieldValuesTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, projectID string, values map[string]string, note func(string, map[string]any) error) error {
	setup, err := projectSetupTx(ctx, tx, projectID)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		value := strings.TrimSpace(values[id])
		var field *SpaceProjectField
		for index := range setup.Fields {
			if setup.Fields[index].ID == id {
				field = &setup.Fields[index]
			}
		}
		if field == nil || !fieldValueValid(*field, value, true) || (field.Required && value == "") {
			return ErrSpaceInvalid
		}
		if value == "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_field_values WHERE task_id=$1 AND field_id=$2`, taskID, id); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value) VALUES($1,$2,$3,$4)
			ON CONFLICT (task_id,field_id) DO UPDATE SET value=EXCLUDED.value`, spaceID, taskID, id, value); err != nil {
			return err
		}
		if err := note("field", map[string]any{"name": field.Name, "to": value}); err != nil {
			return err
		}
	}
	return nil
}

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

func repeatTaskTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actor taskActor) error {
	var raw []byte
	var projectID, startOn, dueOn, key string
	var number int64
	err := tx.QueryRowContext(ctx, `SELECT t.recurrence,t.project_id,COALESCE(to_char(t.start_on,'YYYY-MM-DD'),''),COALESCE(to_char(t.due_on,'YYYY-MM-DD'),''),p.key,t.number
		FROM space_tasks t JOIN space_projects p ON p.id=t.project_id WHERE t.id=$1`, taskID).Scan(&raw, &projectID, &startOn, &dueOn, &key, &number)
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
	if err := tx.QueryRowContext(ctx, `UPDATE space_projects SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, projectID).Scan(&number2); err != nil {
		return err
	}
	rank, err := taskRankLastTx(ctx, tx, projectID, "todo")
	if err != nil {
		return err
	}
	id := "space_task_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,project_id,number,title,description,status,priority,rank,
			assignee_user_id,assignee_agent_id,start_on,due_on,parent_task_id,created_by_user_id,created_by_agent_id,recurrence,column_id)
		SELECT $1,space_id,project_id,$2,title,description,'todo',priority,$3,assignee_user_id,assignee_agent_id,NULLIF($4,'')::date,NULLIF($5,'')::date,parent_task_id,
			created_by_user_id,created_by_agent_id,recurrence,
			(SELECT c.id FROM space_project_columns c WHERE c.project_id=space_tasks.project_id AND c.kind='todo' ORDER BY c.position,c.id LIMIT 1)
		FROM space_tasks WHERE id=$6`, id, number2, rank, nextStart, nextDue, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id) SELECT space_id,$1,label_id FROM space_task_label_links WHERE task_id=$2`, id, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value) SELECT space_id,$1,field_id,value FROM space_task_field_values WHERE task_id=$2`, id, taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET recurrence=NULL WHERE id=$1`, taskID); err != nil {
		return err
	}
	if err := fillRequiredFieldsTx(ctx, tx, projectID, []string{id}); err != nil {
		return err
	}
	if err := recordTaskActivityTx(ctx, tx, spaceID, id, actor, "created", map[string]any{"repeats": key + "-" + strconv.FormatInt(number, 10)}); err != nil {
		return err
	}
	made, err := spaceTaskTx(ctx, tx, &memberAccess{}, actor.userID, spaceID, id)
	if err != nil {
		return err
	}
	return recordTaskEventTx(ctx, tx, spaceID, actor.userID, "task.created", made)
}

type SpaceTaskTimeEntry struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Note      string     `json:"note"`
}

type SpaceTaskTimeInput struct {
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Note      *string    `json:"note"`
	Stop      bool       `json:"stop"`
}

func spaceTaskTimeTx(ctx context.Context, tx *sql.Tx, taskID string) ([]SpaceTaskTimeEntry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(user_id,''),started_at,ended_at,note FROM space_task_time_entries WHERE task_id=$1 ORDER BY started_at DESC,id LIMIT 500`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceTaskTimeEntry{}
	for rows.Next() {
		var entry SpaceTaskTimeEntry
		if err := rows.Scan(&entry.ID, &entry.UserID, &entry.StartedAt, &entry.EndedAt, &entry.Note); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (db *Database) LogSpaceTaskTime(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskTimeInput) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, _ *memberAccess, actor taskActor, _ string) error {
		note := ""
		if input.Note != nil {
			note = strings.TrimSpace(*input.Note)
			if utf8.RuneCountInString(note) > 500 {
				return ErrSpaceInvalid
			}
		}
		if input.Stop {
			res, err := tx.ExecContext(ctx, `UPDATE space_task_time_entries SET ended_at=greatest(now(),started_at) WHERE task_id=$1 AND user_id=$2 AND ended_at IS NULL`, taskID, userID)
			if err != nil {
				return err
			}
			if count, _ := res.RowsAffected(); count == 0 {
				return ErrSpaceNotFound
			}
			return nil
		}
		started := time.Now()
		if input.StartedAt != nil {
			started = *input.StartedAt
		}
		if input.EndedAt != nil && input.EndedAt.Before(started) {
			return ErrSpaceInvalid
		}
		if input.EndedAt == nil {
			var running bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_task_time_entries WHERE task_id=$1 AND user_id=$2 AND ended_at IS NULL)`, taskID, userID).Scan(&running); err != nil {
				return err
			}
			if running {
				return ErrSpaceConflict
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_time_entries(id,space_id,task_id,user_id,started_at,ended_at,note) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			"space_time_"+uuid.NewString(), spaceID, taskID, userID, started, input.EndedAt, note); err != nil {
			return err
		}
		if input.EndedAt != nil {
			return recordTaskActivityTx(ctx, tx, spaceID, taskID, actor, "time", map[string]any{"seconds": int64(input.EndedAt.Sub(started).Seconds())})
		}
		return nil
	})
}

func (db *Database) UpdateSpaceTaskTime(ctx context.Context, userID, spaceID, taskID, entryID string, input SpaceTaskTimeInput, remove bool) (*SpaceTask, error) {
	return db.touchSpaceTask(ctx, userID, spaceID, taskID, "", func(tx *sql.Tx, access *memberAccess, _ taskActor, creator string) error {
		var owner string
		var started time.Time
		var ended *time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(user_id,''),started_at,ended_at FROM space_task_time_entries WHERE id=$1 AND task_id=$2 FOR UPDATE`, entryID, taskID).Scan(&owner, &started, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if owner != userID && !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if remove {
			_, err := tx.ExecContext(ctx, `DELETE FROM space_task_time_entries WHERE id=$1`, entryID)
			return err
		}
		if input.StartedAt != nil {
			started = *input.StartedAt
		}
		if input.EndedAt != nil {
			ended = input.EndedAt
		}
		if ended != nil && ended.Before(started) {
			return ErrSpaceInvalid
		}
		note := ""
		if input.Note != nil {
			note = strings.TrimSpace(*input.Note)
			if utf8.RuneCountInString(note) > 500 {
				return ErrSpaceInvalid
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_task_time_entries SET started_at=$2,ended_at=$3,note=CASE WHEN $4 THEN $5 ELSE note END WHERE id=$1`,
			entryID, started, ended, input.Note != nil, note)
		return err
	})
}

func fillRequiredFieldsTx(ctx context.Context, tx *sql.Tx, projectID string, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value)
		SELECT t.space_id,t.id,f.id,f.default_value FROM space_tasks t JOIN space_project_fields f ON f.project_id=$1
		WHERE t.id=ANY($2) AND f.required AND f.default_value<>'' ON CONFLICT (task_id,field_id) DO NOTHING`, projectID, pq.Array(taskIDs))
	return err
}
