package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
