package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SpaceTaskLabel struct {
	ID        string    `json:"id"`
	SpaceID   string    `json:"space_id"`
	Name      string    `json:"name"`
	Tone      int       `json:"tone"`
	Position  int       `json:"position"`
	CreatedAt time.Time `json:"created_at"`
}

type SpaceTaskLabelInput struct {
	Name     *string `json:"name"`
	Tone     *int    `json:"tone"`
	Position *int    `json:"position"`
}

const maxSpaceTaskLabels = 200

const taskLabelColumns = `id,space_id,name,tone,position,created_at`

func scanTaskLabel(row interface{ Scan(...any) error }, out *SpaceTaskLabel) error {
	return row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Tone, &out.Position, &out.CreatedAt)
}

func normalizeTaskLabelName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return "", ErrSpaceInvalid
	}
	return name, nil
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
		err := scanTaskLabel(tx.QueryRowContext(ctx, `INSERT INTO space_task_labels(id,space_id,name,tone,position)
			VALUES($1,$2,$3,$4,$5) RETURNING `+taskLabelColumns, "space_task_label_"+uuid.NewString(), spaceID, name, tone, count), out)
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
		_, err := tx.ExecContext(ctx, `UPDATE space_task_labels SET name=$3,tone=$4,position=$5 WHERE space_id=$1 AND id=$2`,
			spaceID, labelID, out.Name, out.Tone, out.Position)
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
