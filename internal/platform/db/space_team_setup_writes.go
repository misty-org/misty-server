package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"sort"
	"strings"
	"time"
)

func replaceTeamColumnsTx(ctx context.Context, tx *sql.Tx, spaceID, teamID string, columns []SpaceTeamColumnInput) error {
	if len(columns) == 0 || len(columns) > maxTeamColumns {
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
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_tasks t JOIN space_team_columns c ON c.id=t.column_id
		WHERE c.team_id=$1 AND NOT (c.id=ANY($2)))`, teamID, pq.Array(keep)).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrSpaceConflict
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_team_columns WHERE team_id=$1 AND NOT (id=ANY($2))`, teamID, pq.Array(keep)); err != nil {
		return err
	}
	for position, column := range columns {
		name, err := cleanName(column.Name, 40)
		if err != nil {
			return err
		}
		if column.ID == "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_team_columns(id,space_id,team_id,name,kind,position) VALUES($1,$2,$3,$4,$5,$6)`,
				"space_column_"+uuid.NewString(), spaceID, teamID, name, column.Kind, position); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_team_columns SET name=$3,kind=$4,position=$5 WHERE team_id=$1 AND id=$2`,
			teamID, column.ID, name, column.Kind, position)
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
	_, err := tx.ExecContext(ctx, `UPDATE space_tasks t SET column_id=(SELECT c.id FROM space_team_columns c WHERE c.team_id=t.team_id AND c.kind=t.status ORDER BY c.position,c.id LIMIT 1)
		WHERE t.team_id=$1 AND t.column_id IS NULL AND t.status IN ('todo','in_progress','in_review','done')`, teamID)
	return err
}

func replaceTeamFieldsTx(ctx context.Context, tx *sql.Tx, spaceID, teamID string, fields []SpaceTeamFieldInput) error {
	if len(fields) > maxTeamFields {
		return ErrSpaceInvalid
	}
	old, err := teamSetupTx(ctx, tx, teamID)
	if err != nil {
		return err
	}
	byID := map[string]SpaceTeamField{}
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
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_team_fields WHERE team_id=$1 AND NOT (id=ANY($2))`, teamID, pq.Array(keep)); err != nil {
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
		field := SpaceTeamField{ID: input.ID, Name: name, Kind: input.Kind, Options: options, HiddenOptions: hidden, Required: input.Required, DefaultValue: strings.TrimSpace(input.DefaultValue)}
		if !fieldValueValid(field, field.DefaultValue, false) || (field.Required && field.DefaultValue == "") {
			return ErrSpaceInvalid
		}
		rawOptions, _ := json.Marshal(options)
		rawHidden, _ := json.Marshal(hidden)
		if input.ID == "" {
			field.ID = "space_field_" + uuid.NewString()
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_team_fields(id,space_id,team_id,name,kind,options,hidden_options,required,default_value,position)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, field.ID, spaceID, teamID, name, input.Kind, rawOptions, rawHidden, field.Required, field.DefaultValue, position); err != nil {
				return err
			}
		} else {
			before := byID[input.ID]
			isChoice := func(kind string) bool { return kind == "select" || kind == "multiselect" }
			if before.Kind != input.Kind && (!isChoice(before.Kind) || !isChoice(input.Kind)) {
				return ErrSpaceInvalid
			}
			if err := checkFieldValuesKeptTx(ctx, tx, before, field); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_team_fields SET name=$2,kind=$3,options=$4,hidden_options=$5,required=$6,default_value=$7,position=$8 WHERE id=$1`,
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
				SELECT space_id,id,$2,$3 FROM space_tasks WHERE team_id=$1 ON CONFLICT (task_id,field_id) DO NOTHING`, teamID, field.ID, field.DefaultValue); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkFieldValuesKeptTx(ctx context.Context, tx *sql.Tx, before, after SpaceTeamField) error {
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

func taskColumnTx(ctx context.Context, tx *sql.Tx, teamID, columnID string) (string, string, error) {
	columnID = strings.TrimSpace(columnID)
	if columnID == "" {
		return "", "", nil
	}
	var kind, name string
	err := tx.QueryRowContext(ctx, `SELECT kind,name FROM space_team_columns WHERE team_id=$1 AND id=$2`, teamID, columnID).Scan(&kind, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrSpaceInvalid
	}
	return kind, name, err
}

func applyTaskFieldValuesTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, teamID string, values map[string]string, note func(string, map[string]any) error) error {
	setup, err := teamSetupTx(ctx, tx, teamID)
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
		var field *SpaceTeamField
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

var teamEstimates = map[string]bool{"": true, "points": true, "linear": true, "sizes": true}

// applyTeamHabitsTx sets how a team works: its color, whether it triages and sizes tasks, and its cycles.
func applyTeamHabitsTx(ctx context.Context, tx *sql.Tx, teamID string, input SpaceTeamSetupInput) error {
	set := func(query string, value any) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_teams SET `+query+`,updated_at=now() WHERE id=$1`, teamID, value)
		return err
	}
	within := func(column string, value *int, least, most int) error {
		if value == nil {
			return nil
		}
		if *value < least || *value > most {
			return ErrSpaceInvalid
		}
		return set(column+`=$2`, *value)
	}
	if err := within("tone", input.Tone, 0, 7); err != nil {
		return err
	}
	if err := within("close_after_months", input.CloseAfterMonths, 0, 12); err != nil {
		return err
	}
	if err := within("archive_after_months", input.ArchiveAfterMonths, 0, 12); err != nil {
		return err
	}
	if input.Triage != nil {
		if err := set(`triage=$2`, *input.Triage); err != nil {
			return err
		}
		if !*input.Triage {
			// Nothing may wait where nobody looks any more.
			if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET status='backlog',revision=revision+1,updated_at=now() WHERE team_id=$1 AND status='triage'`, teamID); err != nil {
				return err
			}
		}
	}
	for column, value := range map[string]*bool{"triage_priority": input.TriagePriority, "cycle_started": input.CycleStarted, "cycle_done": input.CycleDone,
		"close_parents": input.CloseParents, "close_subtasks": input.CloseSubtasks} {
		if value == nil {
			continue
		}
		if err := set(column+`=$2`, *value); err != nil {
			return err
		}
	}
	if input.Estimates != nil {
		if !teamEstimates[*input.Estimates] {
			return ErrSpaceInvalid
		}
		if err := set(`estimates=$2`, *input.Estimates); err != nil {
			return err
		}
	}
	if input.TimeZone != nil {
		if _, err := time.LoadLocation(*input.TimeZone); err != nil || len(*input.TimeZone) > 64 {
			return ErrSpaceInvalid
		}
		if err := set(`time_zone=$2`, *input.TimeZone); err != nil {
			return err
		}
	}
	if err := within("cycle_weekday", input.CycleWeekday, 0, 6); err != nil {
		return err
	}
	if err := within("cycle_weeks", input.CycleWeeks, 0, 8); err != nil {
		return err
	}
	if input.CycleWeeks == nil && input.CycleWeekday == nil {
		return nil
	}
	return startCyclesTx(ctx, tx, teamID, time.Now())
}
