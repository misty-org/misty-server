package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

// SpaceTaskResource is a link pinned to a Space's home, to a team's home or to a project.
type SpaceTaskResource struct {
	ID              string    `json:"id"`
	TeamID          string    `json:"team_id,omitempty"`
	ProjectID       string    `json:"project_id,omitempty"`
	URL             string    `json:"url"`
	Title           string    `json:"title"`
	CreatedByUserID string    `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type SpaceTaskResourceInput struct {
	TeamID    string `json:"team_id"`
	ProjectID string `json:"project_id"`
	URL       string `json:"url"`
	Title     string `json:"title"`
}

const maxTaskResources = 500

func taskResourcesTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]SpaceTaskResource, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,COALESCE(r.team_id,''),COALESCE(r.project_id,''),r.url,r.title,COALESCE(r.created_by_user_id,''),r.created_at
		FROM space_task_resources r WHERE `+where+` ORDER BY r.position,r.created_at,r.id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceTaskResource{}
	for rows.Next() {
		var item SpaceTaskResource
		if err := rows.Scan(&item.ID, &item.TeamID, &item.ProjectID, &item.URL, &item.Title, &item.CreatedByUserID, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (db *Database) SpaceTaskResources(ctx context.Context, userID, spaceID string) ([]SpaceTaskResource, error) {
	items := []SpaceTaskResource{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		items, err = taskResourcesTx(ctx, tx, `r.space_id=$1 AND (r.team_id IS NULL OR permit_sees($2,'team',r.team_id))
			AND (r.project_id IS NULL OR permit_sees($2,'project',r.project_id))`, spaceID, userID)
		if err != nil {
			return err
		}
		teamIDs, projectIDs := []string{}, []string{}
		for _, item := range items {
			teamIDs, projectIDs = append(teamIDs, item.TeamID), append(projectIDs, item.ProjectID)
		}
		return noteRunTaskPlacesTx(ctx, tx, spaceID, teamIDs, nil, projectIDs)
	})
	return items, err
}

func (db *Database) CreateSpaceTaskResource(ctx context.Context, userID, spaceID string, input SpaceTaskResourceInput) (*SpaceTaskResource, error) {
	link, title, err := normalizeTaskLink(SpaceTaskLinkInput{URL: input.URL, Title: input.Title})
	if err != nil || (input.TeamID != "" && input.ProjectID != "") {
		return nil, ErrSpaceInvalid
	}
	var out SpaceTaskResource
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := requireTaskPlaceTx(ctx, tx, userID, spaceID, input.TeamID, input.ProjectID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_task_resources WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= maxTaskResources {
			return ErrSpaceLimit
		}
		id := "task_resource_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_resources(id,space_id,team_id,project_id,url,title,position,created_by_user_id)
			VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5,$6,(SELECT COALESCE(max(position)+1,0) FROM space_task_resources WHERE space_id=$2),$7)`,
			id, spaceID, input.TeamID, input.ProjectID, link, title, userID); err != nil {
			return err
		}
		made, err := taskResourcesTx(ctx, tx, `r.id=$1`, id)
		if err != nil {
			return err
		}
		out = made[0]
		return recordTaskPlaceEventTx(ctx, tx, spaceID, userID, "task_resource.created", id, input.TeamID, input.ProjectID)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) DeleteSpaceTaskResource(ctx context.Context, userID, spaceID, resourceID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var teamID, projectID string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_task_resources WHERE space_id=$1 AND id=$2
			RETURNING COALESCE(team_id,''),COALESCE(project_id,'')`, spaceID, resourceID).Scan(&teamID, &projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireTaskPlaceTx(ctx, tx, userID, spaceID, teamID, projectID); err != nil {
			return err
		}
		return recordTaskPlaceEventTx(ctx, tx, spaceID, userID, "task_resource.removed", resourceID, teamID, projectID)
	})
}

// requireTaskPlaceTx holds for the Space itself, and for a team or project in it that this person sees.
func requireTaskPlaceTx(ctx context.Context, tx *sql.Tx, userID, spaceID, teamID, projectID string) error {
	if projectID != "" {
		return requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID)
	}
	if teamID == "" {
		return nil
	}
	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_teams WHERE space_id=$1 AND id=$2)`, spaceID, teamID).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrSpaceNotFound
	}
	return requireTeamVisibleTx(ctx, tx, userID, teamID)
}

func recordTaskPlaceEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event, entityID, teamID, projectID string) error {
	payload := map[string]any{"id": entityID}
	if teamID != "" {
		payload["team_id"] = teamID
	}
	if projectID != "" {
		payload["project_id"] = projectID
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, entityID, payload)
	return err
}
