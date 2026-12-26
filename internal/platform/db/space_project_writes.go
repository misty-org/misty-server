package db

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type SpaceProjectInput struct {
	Name        *string                  `json:"name"`
	Summary     *string                  `json:"summary"`
	Description *string                  `json:"description"`
	Icon        *string                  `json:"icon"`
	Tone        *int                     `json:"tone"`
	Status      *string                  `json:"status"`
	Priority    *string                  `json:"priority"`
	LeadUserID  *string                  `json:"lead_user_id"`
	MemberIDs   *[]string                `json:"member_ids"`
	TeamIDs     *[]string                `json:"team_ids"`
	StartOn     *string                  `json:"start_on"`
	TargetOn    *string                  `json:"target_on"`
	Milestones  *[]SpaceProjectMilestone `json:"milestones"`
	Archived    *bool                    `json:"archived"`
	Revision    int64                    `json:"revision"`
}

const maxProjectTeams = 20
const maxProjectPeople = 100
const maxProjectMilestones = 50

func recordProjectEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event, projectID string) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, projectID, map[string]any{"project_id": projectID})
	return err
}

func (db *Database) CreateSpaceProject(ctx context.Context, userID, spaceID string, input SpaceProjectInput) (*SpaceProject, error) {
	if input.Name == nil || input.TeamIDs == nil || len(*input.TeamIDs) == 0 {
		return nil, ErrSpaceInvalid
	}
	name, err := cleanName(*input.Name, 80)
	if err != nil {
		return nil, err
	}
	var out *SpaceProject
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_projects WHERE space_id=$1`, spaceID).Scan(&count); err != nil {
			return err
		}
		if count >= maxProjects {
			return ErrSpaceLimit
		}
		id := "project_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_projects(id,space_id,name,position,created_by_user_id)
			VALUES($1,$2,$3,(SELECT COALESCE(max(position)+1,0) FROM space_projects WHERE space_id=$2),$4)`, id, spaceID, name, userID); err != nil {
			return err
		}
		input.Name = nil
		if err := applyProjectInputTx(ctx, tx, userID, spaceID, id, input); err != nil {
			return err
		}
		if out, err = projectTx(ctx, tx, access, userID, spaceID, id); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.created", id)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) UpdateSpaceProject(ctx context.Context, userID, spaceID, projectID string, input SpaceProjectInput) (*SpaceProject, error) {
	var out *SpaceProject
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, projectID); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM space_projects WHERE id=$1 FOR UPDATE`, projectID).Scan(&revision); err != nil {
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		if err := applyProjectInputTx(ctx, tx, userID, spaceID, projectID, input); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET revision=revision+1,updated_at=now() WHERE id=$1`, projectID); err != nil {
			return err
		}
		if out, err = projectTx(ctx, tx, access, userID, spaceID, projectID); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.updated", projectID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceProject(ctx context.Context, userID, spaceID, projectID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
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
		if !project.CanManage {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_projects WHERE id=$1`, projectID); err != nil {
			return err
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.removed", projectID)
	})
}

// ReorderSpaceProjects puts these projects one after another, in the places they already hold among the rest.
func (db *Database) ReorderSpaceProjects(ctx context.Context, userID, spaceID string, ids []string) error {
	if len(ids) == 0 || len(ids) > maxProjects {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-projects:"+spaceID); err != nil {
			return err
		}
		seen := map[string]bool{}
		for position, id := range ids {
			if seen[id] {
				return ErrSpaceInvalid
			}
			seen[id] = true
			if err := requireProjectVisibleTx(ctx, tx, userID, spaceID, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET position=$2 WHERE id=$1`, id, position); err != nil {
				return err
			}
		}
		return recordProjectEventTx(ctx, tx, spaceID, userID, "project.updated", ids[0])
	})
}

func applyProjectInputTx(ctx context.Context, tx *sql.Tx, actorID, spaceID, projectID string, input SpaceProjectInput) error {
	set := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_projects SET `+query+` WHERE id=$1`, append([]any{projectID}, args...)...)
		return err
	}
	text := func(column string, value *string, most int) error {
		if value == nil {
			return nil
		}
		words := strings.TrimSpace(*value)
		if utf8.RuneCountInString(words) > most {
			return ErrSpaceInvalid
		}
		return set(column+`=$2`, words)
	}
	if input.Name != nil {
		name, err := cleanName(*input.Name, 80)
		if err != nil {
			return err
		}
		if err := set(`name=$2`, name); err != nil {
			return err
		}
	}
	if err := text("summary", input.Summary, 255); err != nil {
		return err
	}
	if err := text("description", input.Description, 20000); err != nil {
		return err
	}
	if err := text("icon", input.Icon, 40); err != nil {
		return err
	}
	if input.Tone != nil {
		if *input.Tone < 0 || *input.Tone > 7 {
			return ErrSpaceInvalid
		}
		if err := set(`tone=$2`, *input.Tone); err != nil {
			return err
		}
	}
	if input.Priority != nil {
		if !taskPriorities[*input.Priority] {
			return ErrSpaceInvalid
		}
		if err := set(`priority=$2`, *input.Priority); err != nil {
			return err
		}
	}
	if input.TeamIDs != nil {
		if err := applyProjectTeamsTx(ctx, tx, actorID, spaceID, projectID, *input.TeamIDs); err != nil {
			return err
		}
	}
	if err := applyProjectDatesTx(ctx, tx, projectID, input); err != nil {
		return err
	}
	if input.Status != nil {
		if !projectStatuses[*input.Status] {
			return ErrSpaceInvalid
		}
		// Work that begins without a start date starts today.
		if err := set(`status=$2,completed_at=CASE WHEN $3 THEN COALESCE(completed_at,now()) END,
			start_on=CASE WHEN $2='in_progress' AND start_on IS NULL AND (target_on IS NULL OR target_on>=CURRENT_DATE) THEN CURRENT_DATE ELSE start_on END`,
			*input.Status, projectClosed(*input.Status)); err != nil {
			return err
		}
	}
	if err := applyProjectPeopleTx(ctx, tx, actorID, spaceID, projectID, input); err != nil {
		return err
	}
	if input.Milestones != nil {
		if err := replaceMilestonesTx(ctx, tx, spaceID, projectID, *input.Milestones); err != nil {
			return err
		}
	}
	if input.Archived != nil {
		return set(`archived_at=CASE WHEN $2 THEN COALESCE(archived_at,now()) END`, *input.Archived)
	}
	return nil
}

func validDay(day string) bool {
	if day == "" {
		return true
	}
	_, err := time.Parse("2006-01-02", day)
	return err == nil
}

func applyProjectDatesTx(ctx context.Context, tx *sql.Tx, projectID string, input SpaceProjectInput) error {
	if input.StartOn == nil && input.TargetOn == nil {
		return nil
	}
	var start, target string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(to_char(start_on,'YYYY-MM-DD'),''),COALESCE(to_char(target_on,'YYYY-MM-DD'),'') FROM space_projects WHERE id=$1`,
		projectID).Scan(&start, &target); err != nil {
		return err
	}
	if input.StartOn != nil {
		start = *input.StartOn
	}
	if input.TargetOn != nil {
		target = *input.TargetOn
	}
	if !validDay(start) || !validDay(target) || (start != "" && target != "" && start > target) {
		return ErrSpaceInvalid
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_projects SET start_on=NULLIF($2,'')::date,target_on=NULLIF($3,'')::date WHERE id=$1`, projectID, start, target)
	return err
}

func cleanIDs(raw []string, most int) ([]string, error) {
	seen, out := map[string]bool{}, []string{}
	for _, id := range raw {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > most {
		return nil, ErrSpaceInvalid
	}
	return out, nil
}

// applyProjectTeamsTx sets which of the teams this person sees work on a project. Teams they don't see stay on it.
func applyProjectTeamsTx(ctx context.Context, tx *sql.Tx, actorID, spaceID, projectID string, raw []string) error {
	teams, err := cleanIDs(raw, maxProjectTeams)
	if err != nil || len(teams) == 0 {
		return ErrSpaceInvalid
	}
	var known int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_teams WHERE space_id=$1 AND id=ANY($2) AND misty_sees_team(id,$3)`,
		spaceID, pq.Array(teams), actorID).Scan(&known); err != nil {
		return err
	}
	if known != len(teams) {
		return ErrSpaceInvalid
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_teams WHERE project_id=$1 AND NOT (team_id=ANY($2)) AND misty_sees_team(team_id,$3)`,
		projectID, pq.Array(teams), actorID); err != nil {
		return err
	}
	for position, id := range teams {
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_teams(project_id,team_id,space_id,position) VALUES($1,$2,$3,$4)
			ON CONFLICT(project_id,team_id) DO UPDATE SET position=EXCLUDED.position`, projectID, id, spaceID, position); err != nil {
			return err
		}
	}
	// The tasks of a team that left the project leave it too.
	_, err = tx.ExecContext(ctx, `UPDATE space_tasks t SET project_id=NULL,milestone_id=NULL,revision=revision+1,updated_at=now()
		WHERE t.project_id=$1 AND NOT EXISTS(SELECT 1 FROM space_project_teams w WHERE w.project_id=$1 AND w.team_id=t.team_id)`, projectID)
	return err
}

func applyProjectPeopleTx(ctx context.Context, tx *sql.Tx, actorID, spaceID, projectID string, input SpaceProjectInput) error {
	if input.LeadUserID != nil {
		lead := strings.TrimSpace(*input.LeadUserID)
		if err := requireProjectReadersTx(ctx, tx, projectID, []string{lead}); lead != "" && err != nil {
			return err
		}
		var before string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(lead_user_id,'') FROM space_projects WHERE id=$1`, projectID).Scan(&before); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_projects SET lead_user_id=NULLIF($2,'') WHERE id=$1`, projectID, lead); err != nil {
			return err
		}
		if lead != "" && lead != before {
			if err := tellProjectInboxTx(ctx, tx, spaceID, projectID, actorID, "project_lead", nil, []string{lead}); err != nil {
				return err
			}
		}
	}
	if input.MemberIDs == nil {
		return nil
	}
	people, err := cleanIDs(*input.MemberIDs, maxProjectPeople)
	if err != nil {
		return err
	}
	if err := requireProjectReadersTx(ctx, tx, projectID, people); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_people WHERE project_id=$1`, projectID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_project_people(project_id,user_id,space_id) SELECT $1,unnest($2::text[]),$3`, projectID, pq.Array(people), spaceID)
	return err
}

func requireProjectReadersTx(ctx context.Context, tx *sql.Tx, projectID string, users []string) error {
	var outside bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM unnest($2::text[]) u WHERE NOT misty_sees_project($1,u))`, projectID, pq.Array(users)).Scan(&outside); err != nil {
		return err
	}
	if outside {
		return ErrSpaceInvalid
	}
	return nil
}

func replaceMilestonesTx(ctx context.Context, tx *sql.Tx, spaceID, projectID string, milestones []SpaceProjectMilestone) error {
	if len(milestones) > maxProjectMilestones {
		return ErrSpaceInvalid
	}
	keep := []string{}
	for _, milestone := range milestones {
		if milestone.ID != "" {
			keep = append(keep, milestone.ID)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_project_milestones WHERE project_id=$1 AND NOT (id=ANY($2))`, projectID, pq.Array(keep)); err != nil {
		return err
	}
	for position, milestone := range milestones {
		name, err := cleanName(milestone.Name, 80)
		if err != nil {
			return err
		}
		description := strings.TrimSpace(milestone.Description)
		if utf8.RuneCountInString(description) > 2000 || !validDay(milestone.TargetOn) {
			return ErrSpaceInvalid
		}
		if milestone.ID == "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_project_milestones(id,project_id,space_id,name,description,target_on,position)
				VALUES($1,$2,$3,$4,$5,NULLIF($6,'')::date,$7)`, "milestone_"+uuid.NewString(), projectID, spaceID, name, description, milestone.TargetOn, position); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_project_milestones SET name=$3,description=$4,target_on=NULLIF($5,'')::date,position=$6
			WHERE project_id=$1 AND id=$2`, projectID, milestone.ID, name, description, milestone.TargetOn, position)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return ErrSpaceInvalid
		}
	}
	return nil
}
