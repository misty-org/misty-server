package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceTaskLabel struct {
	ID          string `json:"id"`
	SpaceID     string `json:"space_id"`
	Name        string `json:"name"`
	Tone        int    `json:"tone"`
	Position    int    `json:"position"`
	Description string `json:"description"`
	// Group names the labels it is one of. A task has one of them at most.
	Group     string    `json:"group"`
	CreatedAt time.Time `json:"created_at"`
}

type SpaceTaskLabelInput struct {
	Name        *string `json:"name"`
	Tone        *int    `json:"tone"`
	Position    *int    `json:"position"`
	Description *string `json:"description"`
	Group       *string `json:"group"`
}

type SpaceTaskLabelMergeInput struct {
	Into string `json:"into"`
}

const maxSpaceTaskLabels = 200

const taskLabelColumns = `id,space_id,name,tone,position,description,group_name,created_at`

func scanTaskLabel(row interface{ Scan(...any) error }, out *SpaceTaskLabel) error {
	return row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Tone, &out.Position, &out.Description, &out.Group, &out.CreatedAt)
}

func normalizeTaskLabelName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return "", ErrSpaceInvalid
	}
	return name, nil
}

// describe takes what a label is for and the group it is in from what was sent.
func (label *SpaceTaskLabel) describe(input SpaceTaskLabelInput) error {
	if input.Description != nil {
		label.Description = strings.Join(strings.Fields(*input.Description), " ")
	}
	if input.Group != nil {
		label.Group = strings.Join(strings.Fields(*input.Group), " ")
	}
	if utf8.RuneCountInString(label.Description) > 200 || utf8.RuneCountInString(label.Group) > 40 {
		return ErrSpaceInvalid
	}
	return nil
}

// onePerGroupTx leaves the last named label of each group, so that picking another one of a group takes the first one's place.
func onePerGroupTx(ctx context.Context, tx *sql.Tx, labels []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,lower(group_name) FROM space_task_labels WHERE id=ANY($1) AND group_name<>''`, pq.Array(labels))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[string]string{}
	for rows.Next() {
		var id, group string
		if err := rows.Scan(&id, &group); err != nil {
			return nil, err
		}
		groups[id] = group
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	last := map[string]string{}
	for _, id := range labels {
		if group := groups[id]; group != "" {
			last[group] = id
		}
	}
	kept := []string{}
	for _, id := range labels {
		if group := groups[id]; group == "" || last[group] == id {
			kept = append(kept, id)
		}
	}
	return kept, nil
}

func labelEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event string, label *SpaceTaskLabel) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, label.ID, map[string]any{"label_id": label.ID, "label": label})
	return err
}

func (db *Database) SpaceTaskLabels(ctx context.Context, userID, spaceID string) ([]SpaceTaskLabel, error) {
	items := []SpaceTaskLabel{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+taskLabelColumns+` FROM space_task_labels WHERE space_id=$1 ORDER BY position,lower(name) LIMIT $2`,
			spaceID, maxSpaceTaskLabels)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskLabel
			if err := scanTaskLabel(rows, &item); err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (db *Database) CreateSpaceTaskLabel(ctx context.Context, userID, spaceID string, input SpaceTaskLabelInput) (*SpaceTaskLabel, error) {
	if input.Name == nil {
		return nil, ErrSpaceInvalid
	}
	name, err := normalizeTaskLabelName(*input.Name)
	if err != nil {
		return nil, err
	}
	tone := 0
	if input.Tone != nil {
		tone = *input.Tone
	}
	if tone < 0 || tone > 7 {
		return nil, ErrSpaceInvalid
	}
	about := SpaceTaskLabel{}
	if err := about.describe(input); err != nil {
		return nil, err
	}
	out := &SpaceTaskLabel{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_labels WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= maxSpaceTaskLabels {
			return ErrSpaceLimit
		}
		err := scanTaskLabel(tx.QueryRowContext(ctx, `INSERT INTO space_task_labels(id,space_id,name,tone,position,description,group_name)
			VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+taskLabelColumns, "space_task_label_"+uuid.NewString(), spaceID, name, tone, count, about.Description, about.Group), out)
		if isUniqueViolation(err) {
			return ErrSpaceConflict
		}
		if err != nil {
			return err
		}
		return labelEventTx(ctx, tx, spaceID, userID, "task_label.created", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) UpdateSpaceTaskLabel(ctx context.Context, userID, spaceID, labelID string, input SpaceTaskLabelInput) (*SpaceTaskLabel, error) {
	out := &SpaceTaskLabel{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := scanTaskLabel(tx.QueryRowContext(ctx, `SELECT `+taskLabelColumns+` FROM space_task_labels WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, labelID), out); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if input.Name != nil {
			name, err := normalizeTaskLabelName(*input.Name)
			if err != nil {
				return err
			}
			out.Name = name
		}
		if input.Tone != nil {
			if *input.Tone < 0 || *input.Tone > 7 {
				return ErrSpaceInvalid
			}
			out.Tone = *input.Tone
		}
		if input.Position != nil {
			out.Position = *input.Position
		}
		if err := out.describe(input); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE space_task_labels SET name=$3,tone=$4,position=$5,description=$6,group_name=$7 WHERE space_id=$1 AND id=$2`,
			spaceID, labelID, out.Name, out.Tone, out.Position, out.Description, out.Group)
		if isUniqueViolation(err) {
			return ErrSpaceConflict
		}
		if err != nil {
			return err
		}
		return labelEventTx(ctx, tx, spaceID, userID, "task_label.updated", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceTaskLabel(ctx context.Context, userID, spaceID, labelID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionTasksManage) {
			return ErrSpaceForbidden
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM space_task_labels WHERE space_id=$1 AND id=$2`, spaceID, labelID)
		if err != nil {
			return err
		}
		if removed, err := result.RowsAffected(); err != nil || removed == 0 {
			if err == nil {
				err = ErrSpaceNotFound
			}
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "task_label.removed", labelID, map[string]any{"label_id": labelID})
		return err
	})
}

// MergeSpaceTaskLabel puts another label on every task and template that has this one, and deletes this one.
func (db *Database) MergeSpaceTaskLabel(ctx context.Context, userID, spaceID, labelID string, input SpaceTaskLabelMergeInput) error {
	into := strings.TrimSpace(input.Into)
	if into == "" || into == labelID {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionTasksManage) {
			return ErrSpaceForbidden
		}
		known, err := idsTx(ctx, tx, `SELECT id FROM space_task_labels WHERE space_id=$1 AND id=ANY($2) ORDER BY id FOR UPDATE`, spaceID, pq.Array([]string{labelID, into}))
		if err != nil {
			return err
		}
		if len(known) != 2 {
			return ErrSpaceNotFound
		}
		tasks, err := idsTx(ctx, tx, `SELECT task_id FROM space_task_label_links WHERE label_id=$1 ORDER BY task_id`, labelID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id)
			SELECT space_id,task_id,$2 FROM space_task_label_links WHERE label_id=$1 ON CONFLICT DO NOTHING`, labelID, into); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_task_templates SET label_ids=(label_ids-$2::text)||CASE WHEN label_ids ? $3::text THEN '[]'::jsonb ELSE to_jsonb(ARRAY[$3::text]) END
			WHERE space_id=$1 AND label_ids ? $2::text`, spaceID, labelID, into); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_labels WHERE id=$1`, labelID); err != nil {
			return err
		}
		for _, id := range tasks {
			if err := tellOfTaskTx(ctx, tx, spaceID, userID, id); err != nil {
				return err
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "task_label.removed", labelID, map[string]any{"label_id": labelID, "into": into})
		return err
	})
}
