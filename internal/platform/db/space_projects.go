package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"
)

// SpaceProject is a piece of work with an end that one or more teams share.
type SpaceProject struct {
	ID                      string                  `json:"id"`
	SpaceID                 string                  `json:"space_id"`
	Name                    string                  `json:"name"`
	Summary                 string                  `json:"summary"`
	Icon                    string                  `json:"icon"`
	Tone                    int                     `json:"tone"`
	Status                  string                  `json:"status"`
	Priority                string                  `json:"priority"`
	LeadUserID              string                  `json:"lead_user_id,omitempty"`
	MemberIDs               []string                `json:"member_ids"`
	TeamIDs                 []string                `json:"team_ids"`
	RepositoryURL           string                  `json:"repository_url,omitempty"`
	RepositoryDefaultBranch string                  `json:"repository_default_branch,omitempty"`
	StartOn                 string                  `json:"start_on,omitempty"`
	TargetOn                string                  `json:"target_on,omitempty"`
	Position                int                     `json:"position"`
	Milestones              []SpaceProjectMilestone `json:"milestones"`
	Health                  string                  `json:"health,omitempty"`
	HealthAt                *time.Time              `json:"health_at,omitempty"`
	TaskCount               int                     `json:"task_count"`
	StartedCount            int                     `json:"started_count"`
	DoneCount               int                     `json:"done_count"`
	CreatedByUserID         string                  `json:"created_by_user_id,omitempty"`
	CanManage               bool                    `json:"can_manage"`
	Revision                int64                   `json:"revision"`
	CompletedAt             *time.Time              `json:"completed_at,omitempty"`
	ArchivedAt              *time.Time              `json:"archived_at,omitempty"`
	CreatedAt               time.Time               `json:"created_at"`
	UpdatedAt               time.Time               `json:"updated_at"`
}

type SpaceProjectMilestone struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	TargetOn    string `json:"target_on,omitempty"`
}

type SpaceProjectDetail struct {
	Project     SpaceProject         `json:"project"`
	Description string               `json:"description"`
	Updates     []SpaceProjectUpdate `json:"updates"`
	Resources   []SpaceTaskResource  `json:"resources"`
}

var projectStatuses = map[string]bool{"backlog": true, "planned": true, "in_progress": true, "completed": true, "canceled": true}

func projectClosed(status string) bool { return status == "completed" || status == "canceled" }

const maxProjects = 500

const projectColumns = `p.id,p.space_id,p.name,p.summary,p.icon,p.tone,p.status,p.priority,COALESCE(p.lead_user_id,''),
	COALESCE((SELECT array_agg(w.user_id ORDER BY w.user_id) FROM space_project_people w WHERE w.project_id=p.id),'{}'),
	COALESCE((SELECT array_agg(w.team_id ORDER BY w.position,w.team_id) FROM space_project_teams w WHERE w.project_id=p.id),'{}'),
	p.repository_url,p.repository_default_branch,
	COALESCE(to_char(p.start_on,'YYYY-MM-DD'),''),COALESCE(to_char(p.target_on,'YYYY-MM-DD'),''),p.position,
	COALESCE((SELECT json_agg(json_build_object('id',m.id,'name',m.name,'description',m.description,
		'target_on',COALESCE(to_char(m.target_on,'YYYY-MM-DD'),'')) ORDER BY m.position,m.id) FROM space_project_milestones m WHERE m.project_id=p.id),'[]'),
	COALESCE(news.health,''),news.created_at,work.tasks,work.started,work.done,
	COALESCE(p.created_by_user_id,''),p.revision,p.completed_at,p.archived_at,p.created_at,p.updated_at`

const projectJoins = ` FROM space_projects p
	LEFT JOIN LATERAL (SELECT u.health,u.created_at FROM space_project_updates u WHERE u.project_id=p.id ORDER BY u.created_at DESC,u.id LIMIT 1) news ON true
	CROSS JOIN LATERAL (SELECT count(*) AS tasks,count(*) FILTER (WHERE t.status IN ('in_progress','in_review')) AS started,
		count(*) FILTER (WHERE t.status='done') AS done FROM space_tasks t
		WHERE t.project_id=p.id AND t.archived_at IS NULL AND t.status NOT IN ('canceled','triage')) work`

func scanProject(row interface{ Scan(...any) error }, access *memberAccess, userID string) (*SpaceProject, error) {
	out := &SpaceProject{}
	var milestones []byte
	if err := row.Scan(&out.ID, &out.SpaceID, &out.Name, &out.Summary, &out.Icon, &out.Tone, &out.Status, &out.Priority, &out.LeadUserID,
		pq.Array(&out.MemberIDs), pq.Array(&out.TeamIDs), &out.RepositoryURL, &out.RepositoryDefaultBranch, &out.StartOn, &out.TargetOn, &out.Position, &milestones, &out.Health, &out.HealthAt,
		&out.TaskCount, &out.StartedCount, &out.DoneCount, &out.CreatedByUserID, &out.Revision, &out.CompletedAt, &out.ArchivedAt,
		&out.CreatedAt, &out.UpdatedAt); err != nil {
		return nil, err
	}
	out.CanManage = canManageTaskContent(access, out.CreatedByUserID, userID) || (out.LeadUserID != "" && out.LeadUserID == userID)
	return out, json.Unmarshal(milestones, &out.Milestones)
}

func requireProjectVisibleTx(ctx context.Context, tx *sql.Tx, userID, spaceID, projectID string) error {
	var sees bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_projects WHERE space_id=$1 AND id=$2) AND permit_sees($3,'project',$2)`,
		spaceID, projectID, userID).Scan(&sees); err != nil {
		return err
	}
	if !sees {
		return ErrSpaceNotFound
	}
	return nil
}

// withoutTeams leaves out the teams this person doesn't see, whose names and number are not theirs to know.
func (p *SpaceProject) withoutTeams(hidden map[string]bool) {
	seen := []string{}
	for _, id := range p.TeamIDs {
		if !hidden[id] {
			seen = append(seen, id)
		}
	}
	p.TeamIDs = seen
}

func projectTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, spaceID, projectID string) (*SpaceProject, error) {
	out, err := scanProject(tx.QueryRowContext(ctx, `SELECT `+projectColumns+projectJoins+` WHERE p.space_id=$1 AND p.id=$2`, spaceID, projectID), access, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
	if err != nil {
		return nil, err
	}
	out.withoutTeams(hidden)
	return out, nil
}

func (db *Database) SpaceProjects(ctx context.Context, userID, spaceID string) ([]SpaceProject, error) {
	items, teamIDs := []SpaceProject{}, []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+projectColumns+projectJoins+` WHERE p.space_id=$1 AND permit_sees($2,'project',p.id)
			ORDER BY p.archived_at IS NOT NULL,p.position,p.created_at DESC,p.id LIMIT $3`, spaceID, userID, maxProjects)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanProject(rows, access, userID)
			if err != nil {
				return err
			}
			item.withoutTeams(hidden)
			items = append(items, *item)
			teamIDs = append(teamIDs, item.TeamIDs...)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "team", teamIDs)
	})
	return items, err
}

func (db *Database) SpaceProjectDetail(ctx context.Context, userID, spaceID, projectID string) (*SpaceProjectDetail, error) {
	out := &SpaceProjectDetail{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		project, err := projectTx(ctx, tx, access, userID, spaceID, projectID)
		if err != nil {
			return err
		}
		out.Project = *project
		if err := tx.QueryRowContext(ctx, `SELECT description FROM space_projects WHERE id=$1`, projectID).Scan(&out.Description); err != nil {
			return err
		}
		if out.Updates, err = projectUpdatesTx(ctx, tx, userID, `u.project_id=$1`, projectID); err != nil {
			return err
		}
		out.Resources, err = taskResourcesTx(ctx, tx, `r.project_id=$1`, projectID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
