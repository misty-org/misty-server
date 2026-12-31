package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceTeamColumn struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Position int    `json:"position"`
}

type SpaceTeamField struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Options       []string `json:"options"`
	HiddenOptions []string `json:"hidden_options"`
	Required      bool     `json:"required"`
	DefaultValue  string   `json:"default_value"`
	Position      int      `json:"position"`
}

type SpaceTeamSetup struct {
	TeamID string `json:"team_id"`
	Icon   string `json:"icon"`
	Tone   int    `json:"tone"`
	// Triage holds what people outside the team ask of it until someone in the team takes it.
	Triage bool `json:"triage"`
	// TriagePriority asks for a priority before a task may leave triage for the team's work.
	TriagePriority bool `json:"triage_priority"`
	// Estimates is empty for a team that doesn't size its tasks, and otherwise names the scale: points, linear or sizes.
	Estimates string `json:"estimates"`
	// CycleWeeks is how long the team's cycles are. Zero means it has none.
	CycleWeeks   int `json:"cycle_weeks"`
	CycleWeekday int `json:"cycle_weekday"`
	// CycleStarted and CycleDone put a task that is started or finished outside a cycle in the current one.
	CycleStarted bool `json:"cycle_started"`
	CycleDone    bool `json:"cycle_done"`
	// CloseAfterMonths cancels an open task that nobody touched for so long, and ArchiveAfterMonths puts a closed one away.
	// Zero is never.
	CloseAfterMonths   int `json:"close_after_months"`
	ArchiveAfterMonths int `json:"archive_after_months"`
	// CloseParents finishes a task once its last subtask is finished, and CloseSubtasks finishes its subtasks with it.
	CloseParents    bool                `json:"close_parents"`
	CloseSubtasks   bool                `json:"close_subtasks"`
	TimeZone        string              `json:"time_zone"`
	IncludeSubtasks bool                `json:"include_subtasks"`
	Columns         []SpaceTeamColumn   `json:"columns"`
	Fields          []SpaceTeamField    `json:"fields"`
	Templates       []SpaceTaskTemplate `json:"templates"`
}

type SpaceTeamColumnInput struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type SpaceTeamFieldInput struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Options       []string `json:"options"`
	HiddenOptions []string `json:"hidden_options"`
	Required      bool     `json:"required"`
	DefaultValue  string   `json:"default_value"`
}

type SpaceTeamSetupInput struct {
	Icon               *string                   `json:"icon"`
	Tone               *int                      `json:"tone"`
	Triage             *bool                     `json:"triage"`
	TriagePriority     *bool                     `json:"triage_priority"`
	Estimates          *string                   `json:"estimates"`
	CycleWeeks         *int                      `json:"cycle_weeks"`
	CycleWeekday       *int                      `json:"cycle_weekday"`
	CycleStarted       *bool                     `json:"cycle_started"`
	CycleDone          *bool                     `json:"cycle_done"`
	CloseAfterMonths   *int                      `json:"close_after_months"`
	ArchiveAfterMonths *int                      `json:"archive_after_months"`
	CloseParents       *bool                     `json:"close_parents"`
	CloseSubtasks      *bool                     `json:"close_subtasks"`
	TimeZone           *string                   `json:"time_zone"`
	IncludeSubtasks    *bool                     `json:"include_subtasks"`
	Columns            *[]SpaceTeamColumnInput   `json:"columns"`
	Fields             *[]SpaceTeamFieldInput    `json:"fields"`
	Templates          *[]SpaceTaskTemplateInput `json:"templates"`
}

var columnKinds = map[string]bool{"todo": true, "in_progress": true, "in_review": true, "done": true}
var fieldKinds = map[string]bool{"text": true, "number": true, "date": true, "select": true, "multiselect": true, "checkbox": true}

const maxTeamColumns = 20
const maxTeamFields = 30
const maxFieldOptions = 100

func defaultTeamColumns() []SpaceTeamColumn {
	return []SpaceTeamColumn{
		{ID: "", Name: "Todo", Kind: "todo", Position: 0},
		{ID: "", Name: "In progress", Kind: "in_progress", Position: 1},
		{ID: "", Name: "In review", Kind: "in_review", Position: 2},
		{ID: "", Name: "Done", Kind: "done", Position: 3},
	}
}

func teamSetupTx(ctx context.Context, tx *sql.Tx, teamID string) (SpaceTeamSetup, error) {
	setup := SpaceTeamSetup{TeamID: teamID, IncludeSubtasks: true,
		Columns: []SpaceTeamColumn{}, Fields: []SpaceTeamField{}, Templates: []SpaceTaskTemplate{}}
	setup.CycleWeekday, setup.CycleStarted, setup.CycleDone = 1, true, true
	err := tx.QueryRowContext(ctx, `SELECT icon,include_subtasks,tone,triage,triage_priority,estimates,
		cycle_weeks,cycle_weekday,cycle_started,cycle_done,time_zone,close_after_months,archive_after_months,close_parents,close_subtasks FROM space_teams WHERE id=$1`, teamID).
		Scan(&setup.Icon, &setup.IncludeSubtasks, &setup.Tone, &setup.Triage, &setup.TriagePriority, &setup.Estimates,
			&setup.CycleWeeks, &setup.CycleWeekday, &setup.CycleStarted, &setup.CycleDone, &setup.TimeZone,
			&setup.CloseAfterMonths, &setup.ArchiveAfterMonths, &setup.CloseParents, &setup.CloseSubtasks)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return setup, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,kind,position FROM space_team_columns WHERE team_id=$1 ORDER BY position,id`, teamID)
	if err != nil {
		return setup, err
	}
	for rows.Next() {
		var column SpaceTeamColumn
		if err := rows.Scan(&column.ID, &column.Name, &column.Kind, &column.Position); err != nil {
			rows.Close()
			return setup, err
		}
		setup.Columns = append(setup.Columns, column)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return setup, err
	}
	if len(setup.Columns) == 0 {
		setup.Columns = defaultTeamColumns()
	}
	fields, err := tx.QueryContext(ctx, `SELECT id,name,kind,options,hidden_options,required,default_value,position FROM space_team_fields
		WHERE team_id=$1 ORDER BY position,id`, teamID)
	if err != nil {
		return setup, err
	}
	for fields.Next() {
		var field SpaceTeamField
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
	if err := cmp.Or(fields.Err(), fields.Close()); err != nil {
		return setup, err
	}
	setup.Templates, err = taskTemplatesTx(ctx, tx, teamID, setup.Fields)
	return setup, err
}

func (db *Database) SpaceTeamSetups(ctx context.Context, userID, spaceID string) ([]SpaceTeamSetup, error) {
	out := []SpaceTeamSetup{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM space_teams WHERE space_id=$1 ORDER BY position,created_at`, spaceID)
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
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		ids = slices.DeleteFunc(ids, func(id string) bool { return hidden[id] })
		for _, id := range ids {
			setup, err := teamSetupTx(ctx, tx, id)
			if err != nil {
				return err
			}
			out = append(out, setup)
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "team", ids)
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

func fieldValueValid(field SpaceTeamField, value string, allowHidden bool) bool {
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

func (db *Database) UpdateSpaceTeamSetup(ctx context.Context, userID, spaceID, teamID string, input SpaceTeamSetupInput) (*SpaceTeamSetup, error) {
	var out SpaceTeamSetup
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var locked string
		err := tx.QueryRowContext(ctx, `SELECT id FROM space_teams WHERE space_id=$1 AND id=$2 FOR UPDATE`, spaceID, teamID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireTeamAdminTx(ctx, tx, teamID, userID); err != nil {
			return err
		}
		if input.Icon != nil {
			icon := strings.TrimSpace(*input.Icon)
			if utf8.RuneCountInString(icon) > 40 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_teams SET icon=$2,updated_at=now() WHERE id=$1`, teamID, icon); err != nil {
				return err
			}
		}
		if input.IncludeSubtasks != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_teams SET include_subtasks=$2,updated_at=now() WHERE id=$1`, teamID, *input.IncludeSubtasks); err != nil {
				return err
			}
		}
		if err := applyTeamHabitsTx(ctx, tx, teamID, input); err != nil {
			return err
		}
		if input.Columns != nil {
			if err := replaceTeamColumnsTx(ctx, tx, spaceID, teamID, *input.Columns); err != nil {
				return err
			}
		}
		if input.Fields != nil {
			if err := replaceTeamFieldsTx(ctx, tx, spaceID, teamID, *input.Fields); err != nil {
				return err
			}
		}
		if input.Templates != nil {
			if err := replaceTaskTemplatesTx(ctx, tx, spaceID, teamID, *input.Templates); err != nil {
				return err
			}
		}
		if out, err = teamSetupTx(ctx, tx, teamID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "team.updated", teamID, map[string]any{"team_id": teamID, "setup": out})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
