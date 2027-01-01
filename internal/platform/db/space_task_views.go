package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// SpaceTaskView is a saved way to look at tasks or projects. The apps decide what its config holds.
type SpaceTaskView struct {
	ID          string          `json:"id"`
	SpaceID     string          `json:"space_id"`
	TeamID      string          `json:"team_id,omitempty"`
	ProjectID   string          `json:"project_id,omitempty"`
	OwnerUserID string          `json:"owner_user_id"`
	Shared      bool            `json:"shared"`
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Icon        string          `json:"icon"`
	Tone        int             `json:"tone"`
	Config      json.RawMessage `json:"config"`
	Position    int             `json:"position"`
	CanManage   bool            `json:"can_manage"`
	Revision    int64           `json:"revision"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

type SpaceTaskViewInput struct {
	TeamID      string           `json:"team_id"`
	ProjectID   string           `json:"project_id"`
	Kind        string           `json:"kind"`
	Shared      *bool            `json:"shared"`
	Name        *string          `json:"name"`
	Description *string          `json:"description"`
	Icon        *string          `json:"icon"`
	Tone        *int             `json:"tone"`
	Config      *json.RawMessage `json:"config"`
	Position    *int             `json:"position"`
	Revision    int64            `json:"revision"`
}

const maxTaskViews = 500
const maxViewConfigBytes = 32 << 10

const taskViewColumns = `v.id,v.space_id,COALESCE(v.team_id,''),COALESCE(v.project_id,''),v.owner_user_id,v.shared,v.kind,v.name,v.description,
	v.icon,v.tone,v.config,v.position,v.revision,v.created_at,v.updated_at`

const taskViewVisible = `(v.shared OR v.owner_user_id=$2) AND (v.team_id IS NULL OR permit_sees($2,'team',v.team_id))
	AND (v.project_id IS NULL OR permit_sees($2,'project',v.project_id))`

func scanTaskView(row interface{ Scan(...any) error }, access *memberAccess, userID string) (*SpaceTaskView, error) {
	out := &SpaceTaskView{}
	var config []byte
	if err := row.Scan(&out.ID, &out.SpaceID, &out.TeamID, &out.ProjectID, &out.OwnerUserID, &out.Shared, &out.Kind, &out.Name, &out.Description,
		&out.Icon, &out.Tone, &config, &out.Position, &out.Revision, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return nil, err
	}
	out.Config = json.RawMessage(config)
	out.CanManage = canManageTaskContent(access, out.OwnerUserID, userID)
	return out, nil
}

func taskViewTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, spaceID, viewID string) (*SpaceTaskView, error) {
	out, err := scanTaskView(tx.QueryRowContext(ctx, `SELECT `+taskViewColumns+` FROM space_task_views v WHERE v.space_id=$1 AND v.id=$3 AND `+taskViewVisible,
		spaceID, userID, viewID), access, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return out, err
}

func (db *Database) SpaceTaskViews(ctx context.Context, userID, spaceID string) ([]SpaceTaskView, error) {
	items := []SpaceTaskView{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+taskViewColumns+` FROM space_task_views v WHERE v.space_id=$1 AND `+taskViewVisible+`
			ORDER BY v.position,v.created_at,v.id LIMIT $3`, spaceID, userID, 2*maxTaskViews)
		if err != nil {
			return err
		}
		defer rows.Close()
		teamIDs, projectIDs := []string{}, []string{}
		for rows.Next() {
			item, err := scanTaskView(rows, access, userID)
			if err != nil {
				return err
			}
			items = append(items, *item)
			teamIDs, projectIDs = append(teamIDs, item.TeamID), append(projectIDs, item.ProjectID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		return noteRunTaskPlacesTx(ctx, tx, spaceID, teamIDs, nil, projectIDs)
	})
	return items, err
}

// recordTaskViewEventTx says who may hear of a view, so that nobody learns of one that was never shared with them.
func recordTaskViewEventTx(ctx context.Context, tx *sql.Tx, userID, event string, view *SpaceTaskView, shared bool) error {
	payload := map[string]any{"id": view.ID, "owner_user_id": view.OwnerUserID, "shared": shared}
	if view.TeamID != "" {
		payload["team_id"] = view.TeamID
	}
	if view.ProjectID != "" {
		payload["project_id"] = view.ProjectID
	}
	_, err := recordSpaceEventTx(ctx, tx, view.SpaceID, userID, event, view.ID, payload)
	return err
}

func (db *Database) CreateSpaceTaskView(ctx context.Context, userID, spaceID string, input SpaceTaskViewInput) (*SpaceTaskView, error) {
	kind := input.Kind
	if kind == "" {
		kind = "tasks"
	}
	if input.Name == nil || (kind != "tasks" && kind != "projects") || (input.TeamID != "" && input.ProjectID != "") {
		return nil, ErrSpaceInvalid
	}
	name, err := cleanName(*input.Name, 60)
	if err != nil {
		return nil, err
	}
	var out *SpaceTaskView
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireTaskPlaceTx(ctx, tx, userID, spaceID, input.TeamID, input.ProjectID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_views WHERE space_id=$1 AND owner_user_id=$2`, spaceID, userID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTaskViews {
			return ErrSpaceLimit
		}
		id := "task_view_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_views(id,space_id,team_id,project_id,owner_user_id,kind,name,position)
			VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5,$6,$7,(SELECT COALESCE(max(position)+1,0) FROM space_task_views WHERE space_id=$2))`,
			id, spaceID, input.TeamID, input.ProjectID, userID, kind, name); err != nil {
			return err
		}
		input.Name = nil
		if err := applyTaskViewInputTx(ctx, tx, id, input); err != nil {
			return err
		}
		if out, err = taskViewTx(ctx, tx, access, userID, spaceID, id); err != nil {
			return err
		}
		return recordTaskViewEventTx(ctx, tx, userID, "task_view.created", out, out.Shared)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) UpdateSpaceTaskView(ctx context.Context, userID, spaceID, viewID string, input SpaceTaskViewInput) (*SpaceTaskView, error) {
	var out *SpaceTaskView
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		before, err := taskViewTx(ctx, tx, access, userID, spaceID, viewID)
		if err != nil {
			return err
		}
		if !before.CanManage {
			return ErrSpaceForbidden
		}
		if input.Revision != 0 && input.Revision != before.Revision {
			return ErrSpaceConflict
		}
		if err := applyTaskViewInputTx(ctx, tx, viewID, input); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_task_views SET revision=revision+1,updated_at=now() WHERE id=$1`, viewID); err != nil {
			return err
		}
		out, err = taskViewTx(ctx, tx, access, userID, spaceID, viewID)
		if errors.Is(err, ErrSpaceNotFound) {
			// Someone who manages the Space's views stopped sharing another person's.
			out, err = before, nil
			out.Shared = false
		}
		if err != nil {
			return err
		}
		return recordTaskViewEventTx(ctx, tx, userID, "task_view.updated", out, out.Shared || before.Shared)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceTaskView(ctx context.Context, userID, spaceID, viewID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		view, err := taskViewTx(ctx, tx, access, userID, spaceID, viewID)
		if err != nil {
			return err
		}
		if !view.CanManage {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_views WHERE id=$1`, viewID); err != nil {
			return err
		}
		return recordTaskViewEventTx(ctx, tx, userID, "task_view.removed", view, view.Shared)
	})
}

func applyTaskViewInputTx(ctx context.Context, tx *sql.Tx, viewID string, input SpaceTaskViewInput) error {
	set := func(query string, value any) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_task_views SET `+query+` WHERE id=$1`, viewID, value)
		return err
	}
	if input.Name != nil {
		name, err := cleanName(*input.Name, 60)
		if err != nil {
			return err
		}
		if err := set(`name=$2`, name); err != nil {
			return err
		}
	}
	if input.Description != nil {
		description := strings.TrimSpace(*input.Description)
		if utf8.RuneCountInString(description) > 255 {
			return ErrSpaceInvalid
		}
		if err := set(`description=$2`, description); err != nil {
			return err
		}
	}
	if input.Icon != nil {
		icon := strings.TrimSpace(*input.Icon)
		if utf8.RuneCountInString(icon) > 40 {
			return ErrSpaceInvalid
		}
		if err := set(`icon=$2`, icon); err != nil {
			return err
		}
	}
	if input.Tone != nil {
		if *input.Tone < 0 || *input.Tone > 7 {
			return ErrSpaceInvalid
		}
		if err := set(`tone=$2`, *input.Tone); err != nil {
			return err
		}
	}
	if input.Config != nil {
		var config map[string]json.RawMessage
		if len(*input.Config) > maxViewConfigBytes || json.Unmarshal(*input.Config, &config) != nil || config == nil {
			return ErrSpaceInvalid
		}
		if err := set(`config=$2`, []byte(*input.Config)); err != nil {
			return err
		}
	}
	if input.Position != nil {
		if err := set(`position=$2`, *input.Position); err != nil {
			return err
		}
	}
	if input.Shared != nil {
		return set(`shared=$2`, *input.Shared)
	}
	return nil
}

// SpaceTaskFavorite is something a person keeps at the top of their own sidebar.
type SpaceTaskFavorite struct {
	Kind     string `json:"kind"`
	TargetID string `json:"target_id"`
}

var favoriteKinds = map[string]bool{"task": true, "project": true, "view": true, "team": true, "cycle": true, "label": true}

const maxTaskFavorites = 100

func (db *Database) SpaceTaskFavorites(ctx context.Context, userID, spaceID string) ([]SpaceTaskFavorite, error) {
	items := []SpaceTaskFavorite{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT kind,target_id FROM space_task_favorites WHERE user_id=$1 AND space_id=$2 ORDER BY position,target_id`, userID, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskFavorite
			if err := rows.Scan(&item.Kind, &item.TargetID); err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

// SetSpaceTaskFavorites keeps this whole list, in this order.
func (db *Database) SetSpaceTaskFavorites(ctx context.Context, userID, spaceID string, items []SpaceTaskFavorite) error {
	if len(items) > maxTaskFavorites {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_favorites WHERE user_id=$1 AND space_id=$2`, userID, spaceID); err != nil {
			return err
		}
		for position, item := range items {
			if !favoriteKinds[item.Kind] || item.TargetID == "" || len(item.TargetID) > 128 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_favorites(user_id,space_id,kind,target_id,position) VALUES($1,$2,$3,$4,$5)
				ON CONFLICT DO NOTHING`, userID, spaceID, item.Kind, item.TargetID, position); err != nil {
				return err
			}
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "task_favorites.changed", userID, map[string]any{"user_id": userID})
		return err
	})
}
