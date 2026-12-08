package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceTaskTemplate struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Priority    string            `json:"priority"`
	LabelIDs    []string          `json:"label_ids"`
	Fields      map[string]string `json:"fields"`
	Position    int               `json:"position"`
}

type SpaceTaskTemplateInput struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Priority    string            `json:"priority"`
	LabelIDs    []string          `json:"label_ids"`
	Fields      map[string]string `json:"fields"`
}

const maxTaskTemplates = 30

func taskTemplatesTx(ctx context.Context, tx *sql.Tx, projectID string, fields []SpaceProjectField) ([]SpaceTaskTemplate, error) {
	out := []SpaceTaskTemplate{}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,t.title,t.description,t.priority,
		COALESCE((SELECT jsonb_agg(l.id ORDER BY l.position,l.id) FROM space_task_labels l
			WHERE l.space_id=t.space_id AND t.label_ids ? l.id),'[]'::jsonb),
		t.field_values,t.position
		FROM space_task_templates t WHERE t.project_id=$1 ORDER BY t.position,t.id`, projectID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	known := map[string]bool{}
	for _, field := range fields {
		known[field.ID] = true
	}
	for rows.Next() {
		var template SpaceTaskTemplate
		var labels, values []byte
		if err := rows.Scan(&template.ID, &template.Name, &template.Title, &template.Description, &template.Priority,
			&labels, &values, &template.Position); err != nil {
			return out, err
		}
		template.LabelIDs = []string{}
		_ = json.Unmarshal(labels, &template.LabelIDs)
		stored := map[string]string{}
		_ = json.Unmarshal(values, &stored)
		template.Fields = map[string]string{}
		for id, value := range stored {
			if known[id] && value != "" {
				template.Fields[id] = value
			}
		}
		out = append(out, template)
	}
	return out, rows.Err()
}

func replaceTaskTemplatesTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, templates []SpaceTaskTemplateInput) error {
	if len(templates) > maxTaskTemplates {
		return ErrSpaceInvalid
	}
	setup, err := projectSetupTx(ctx, tx, projectID)
	if err != nil {
		return err
	}
	fields := map[string]SpaceProjectField{}
	for _, field := range setup.Fields {
		fields[field.ID] = field
	}
	known := map[string]bool{}
	for _, template := range setup.Templates {
		known[template.ID] = true
	}
	keep := []string{}
	for _, template := range templates {
		if template.ID == "" {
			continue
		}
		if !known[template.ID] {
			return ErrSpaceInvalid
		}
		keep = append(keep, template.ID)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_templates WHERE project_id=$1 AND NOT (id=ANY($2))`, projectID, pq.Array(keep)); err != nil {
		return err
	}
	for position, input := range templates {
		name, err := cleanName(input.Name, 40)
		if err != nil {
			return err
		}
		title := strings.Join(strings.Fields(input.Title), " ")
		if utf8.RuneCountInString(title) > 240 {
			return ErrSpaceInvalid
		}
		description := strings.TrimRight(input.Description, " \n\t")
		if utf8.RuneCountInString(description) > 20000 {
			return ErrSpaceInvalid
		}
		priority := input.Priority
		if priority == "" {
			priority = "none"
		}
		if !taskPriorities[priority] {
			return ErrSpaceInvalid
		}
		labels, err := templateLabelsTx(ctx, tx, spaceID, input.LabelIDs)
		if err != nil {
			return err
		}
		values := map[string]string{}
		for id, value := range input.Fields {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			field, ok := fields[id]
			if !ok || !fieldValueValid(field, value, false) {
				return ErrSpaceInvalid
			}
			values[id] = value
		}
		rawLabels, _ := json.Marshal(labels)
		rawValues, _ := json.Marshal(values)
		if input.ID == "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_templates(id,space_id,project_id,name,title,description,priority,label_ids,field_values,position)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, "space_task_template_"+uuid.NewString(), spaceID, projectID, name, title, description,
				priority, rawLabels, rawValues, position); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_task_templates SET name=$3,title=$4,description=$5,priority=$6,label_ids=$7,field_values=$8,
			position=$9,updated_at=now() WHERE project_id=$1 AND id=$2`, projectID, input.ID, name, title, description, priority,
			rawLabels, rawValues, position); err != nil {
			return err
		}
	}
	return nil
}

func templateLabelsTx(ctx context.Context, tx *sql.Tx, spaceID string, raw []string) ([]string, error) {
	seen := map[string]bool{}
	labels := []string{}
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			labels = append(labels, id)
		}
	}
	if len(labels) > maxTaskLabels {
		return nil, ErrSpaceInvalid
	}
	if len(labels) == 0 {
		return labels, nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_labels WHERE space_id=$1 AND id=ANY($2)`, spaceID, pq.Array(labels)).Scan(&count); err != nil {
		return nil, err
	}
	if count != len(labels) {
		return nil, ErrSpaceInvalid
	}
	return labels, nil
}
