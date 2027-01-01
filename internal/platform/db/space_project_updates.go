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

// SpaceProjectUpdate is what someone wrote about how a project is going. The newest one gives the project its health.
type SpaceProjectUpdate struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	AuthorUserID string     `json:"author_user_id,omitempty"`
	Health       string     `json:"health"`
	Body         string     `json:"body"`
	CanEdit      bool       `json:"can_edit"`
	EditedAt     *time.Time `json:"edited_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

type SpaceProjectUpdateInput struct {
	Health *string `json:"health"`
	Body   *string `json:"body"`
}

var projectHealths = map[string]bool{"on_track": true, "at_risk": true, "off_track": true}

const maxProjectUpdates = 200

func projectUpdatesTx(ctx context.Context, tx *sql.Tx, userID, where string, args ...any) ([]SpaceProjectUpdate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT u.id,u.project_id,COALESCE(u.author_user_id,''),u.health,u.body,u.edited_at,u.created_at
		FROM space_project_updates u WHERE `+where+` ORDER BY u.created_at DESC,u.id LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceProjectUpdate{}
	for rows.Next() {
		var item SpaceProjectUpdate
		if err := rows.Scan(&item.ID, &item.ProjectID, &item.AuthorUserID, &item.Health, &item.Body, &item.EditedAt, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.CanEdit = item.AuthorUserID == userID
		items = append(items, item)
	}
	return items, rows.Err()
}

// SpaceProjectUpdates is what was said lately about every project someone sees, newest first.
func (db *Database) SpaceProjectUpdates(ctx context.Context, userID, spaceID string) ([]SpaceProjectUpdate, error) {
	items := []SpaceProjectUpdate{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		if items, err = projectUpdatesTx(ctx, tx, userID, `u.space_id=$1 AND permit_sees($2,'project',u.project_id)`, spaceID, userID); err != nil {
			return err
		}
		projectIDs := make([]string, 0, len(items))
		for _, item := range items {
			projectIDs = append(projectIDs, item.ProjectID)
		}
		return noteRunProjectsTx(ctx, tx, spaceID, projectIDs)
	})
	return items, err
}

func (input SpaceProjectUpdateInput) clean() (string, string, error) {
	health, body := "", ""
	if input.Health != nil {
		health = *input.Health
	}
	if input.Body != nil {
		body = strings.TrimSpace(*input.Body)
	}
	if !projectHealths[health] || utf8.RuneCountInString(body) > 10000 {
		return "", "", ErrSpaceInvalid
	}
	return health, body, nil
}

func (db *Database) CreateSpaceProjectUpdate(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectUpdateInput) (*SpaceProjectUpdate, error) {
	health, body, err := input.clean()
	if err != nil {
		return nil, err
	}
	out := &SpaceProjectUpdate{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_project_updates WHERE project_id=$1`, projectID).Scan(&count); err != nil {
			return err
		}
		if count >= maxProjectUpdates {
			return ErrSpaceLimit
		}
		id := "project_update_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_updates(id,project_id,space_id,author_user_id,health,body) VALUES($1,$2,$3,$4,$5,$6)`,
			id, projectID, spaceID, userID, health, body); err != nil {
			return err
		}
		if err := loneUpdateTx(ctx, tx, userID, id, out); err != nil {
			return err
		}
		people, err := idsTx(ctx, tx, `SELECT lead_user_id FROM space_projects WHERE id=$1 AND lead_user_id IS NOT NULL
			UNION SELECT user_id FROM space_project_people WHERE project_id=$1`, projectID)
		if err != nil {
			return err
		}
		if err := tellProjectInboxTx(ctx, tx, spaceID, projectID, userID, "project_update", map[string]any{"health": health, "body": excerpt(body)}, people); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.updated", projectID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func loneUpdateTx(ctx context.Context, tx *sql.Tx, userID, updateID string, out *SpaceProjectUpdate) error {
	items, err := projectUpdatesTx(ctx, tx, userID, `u.id=$1`, updateID)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return ErrSpaceNotFound
	}
	*out = items[0]
	return nil
}

func (db *Database) UpdateSpaceProjectUpdate(ctx context.Context, userID, spaceID, updateID string, input SpaceProjectUpdateInput) (*SpaceProjectUpdate, error) {
	health, body, err := input.clean()
	if err != nil {
		return nil, err
	}
	out := &SpaceProjectUpdate{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var projectID string
		err := tx.QueryRowContext(ctx, `UPDATE space_project_updates SET health=$4,body=$5,edited_at=now()
			WHERE space_id=$1 AND id=$2 AND author_user_id=$3 RETURNING project_id`, spaceID, updateID, userID, health, body).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if err := loneUpdateTx(ctx, tx, userID, updateID, out); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.updated", projectID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceProjectUpdate(ctx context.Context, userID, spaceID, updateID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var projectID, author string
		err = tx.QueryRowContext(ctx, `SELECT project_id,COALESCE(author_user_id,'') FROM space_project_updates WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, updateID).Scan(&projectID, &author)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		if !canManageTaskContent(access, author, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_updates WHERE id=$1`, updateID); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.updated", projectID)
	})
}
