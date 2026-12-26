package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// teamHabitsTx says whether a team triages what others ask of it, and which scale it sizes tasks on.
func teamHabitsTx(ctx context.Context, tx *sql.Tx, teamID string) (triage bool, estimates string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT triage,estimates FROM space_team_setups WHERE team_id=$1`, teamID).Scan(&triage, &estimates)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return triage, estimates, err
}

// ErrTaskNeedsPriority answers a task that leaves triage without the priority its team asks for.
var ErrTaskNeedsPriority = errors.New("the task needs a priority before it leaves triage")

func requireNoTriagePriorityTx(ctx context.Context, tx *sql.Tx, teamID string) error {
	var required bool
	err := tx.QueryRowContext(ctx, `SELECT triage AND triage_priority FROM space_team_setups WHERE team_id=$1`, teamID).Scan(&required)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && required {
		return ErrTaskNeedsPriority
	}
	return err
}

// landingStatusTx is where a task that comes to a team begins. A team that triages looks first at what comes from outside.
func landingStatusTx(ctx context.Context, tx *sql.Tx, teamID, userID, status string) (string, error) {
	triage, _, err := teamHabitsTx(ctx, tx, teamID)
	if err != nil {
		return "", err
	}
	if !triage {
		if status == "triage" {
			return "backlog", nil
		}
		return status, nil
	}
	if taskClosed(status) {
		return status, nil
	}
	var inside bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_team_members WHERE team_id=$1 AND user_id=$2)`, teamID, userID).Scan(&inside); err != nil {
		return "", err
	}
	if !inside {
		return "triage", nil
	}
	return status, nil
}

type taskPlace struct {
	project, milestone, cycle string
	estimate                  *int
}

func taskPlaceTx(ctx context.Context, tx *sql.Tx, taskID string) (taskPlace, error) {
	var place taskPlace
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(project_id,''),COALESCE(milestone_id,''),COALESCE(cycle_id,''),estimate FROM space_tasks WHERE id=$1`, taskID).
		Scan(&place.project, &place.milestone, &place.cycle, &place.estimate)
	return place, err
}

// nameTx reads a name for a line of a task's history, and answers with nothing for something that is gone.
func nameTx(ctx context.Context, tx *sql.Tx, query, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	var name string
	err := tx.QueryRowContext(ctx, query, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// applyTaskPlaceTx puts a task in a project, one of its milestones and a cycle of its team, and sizes it.
func applyTaskPlaceTx(ctx context.Context, tx *sql.Tx, taskID, teamID, actorID string, input SpaceTaskInput,
	set func(string, ...any) error, note func(string, map[string]any) error) error {
	if input.ProjectID == nil && input.MilestoneID == nil && input.CycleID == nil && input.Estimate == nil {
		return nil
	}
	before, err := taskPlaceTx(ctx, tx, taskID)
	if err != nil {
		return err
	}
	after := before
	if input.ProjectID != nil {
		after.project = strings.TrimSpace(*input.ProjectID)
	}
	if after.project != before.project {
		after.milestone = ""
	}
	if input.MilestoneID != nil {
		after.milestone = strings.TrimSpace(*input.MilestoneID)
	}
	if after.project != before.project || after.milestone != before.milestone {
		if err := requireTaskProjectTx(ctx, tx, teamID, actorID, after, before); err != nil {
			return err
		}
		if err := set(`project_id=NULLIF($2,''),milestone_id=NULLIF($3,'')`, after.project, after.milestone); err != nil {
			return err
		}
	}
	if after.project != before.project {
		name, err := nameTx(ctx, tx, `SELECT name FROM space_projects WHERE id=$1`, after.project)
		if err != nil {
			return err
		}
		if err := note("project", map[string]any{"from_id": before.project, "to_id": after.project, "to": name}); err != nil {
			return err
		}
	}
	if after.milestone != before.milestone && after.milestone != "" {
		name, err := nameTx(ctx, tx, `SELECT name FROM space_project_milestones WHERE id=$1`, after.milestone)
		if err != nil {
			return err
		}
		if err := note("milestone", map[string]any{"to": name}); err != nil {
			return err
		}
	}
	if err := applyTaskCycleTx(ctx, tx, teamID, input.CycleID, before.cycle, set, note); err != nil {
		return err
	}
	if input.Estimate == nil {
		return nil
	}
	if string(input.Estimate) != "null" {
		var size int
		if err := json.Unmarshal(input.Estimate, &size); err != nil || size < 0 || size > 64 {
			return ErrSpaceInvalid
		}
		after.estimate = &size
	} else {
		after.estimate = nil
	}
	if before.estimate == after.estimate || (before.estimate != nil && after.estimate != nil && *before.estimate == *after.estimate) {
		return nil
	}
	if err := set(`estimate=$2`, after.estimate); err != nil {
		return err
	}
	return note("estimate", map[string]any{"from": before.estimate, "to": after.estimate})
}

func requireTaskProjectTx(ctx context.Context, tx *sql.Tx, teamID, actorID string, after, before taskPlace) error {
	if after.project == "" {
		if after.milestone != "" {
			return ErrSpaceInvalid
		}
		return nil
	}
	var fits bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_project_teams WHERE project_id=$1 AND team_id=$2)
		AND ($1=$4 OR misty_sees_project($1,$3)) AND ($5='' OR EXISTS(SELECT 1 FROM space_project_milestones WHERE id=$5 AND project_id=$1))`,
		after.project, teamID, actorID, before.project, after.milestone).Scan(&fits); err != nil {
		return err
	}
	if !fits {
		return ErrSpaceInvalid
	}
	return nil
}

func applyTaskCycleTx(ctx context.Context, tx *sql.Tx, teamID string, wanted *string, before string,
	set func(string, ...any) error, note func(string, map[string]any) error) error {
	if wanted == nil || strings.TrimSpace(*wanted) == before {
		return nil
	}
	cycle := strings.TrimSpace(*wanted)
	name := ""
	if cycle != "" {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(name,''),'Cycle '||number) FROM space_team_cycles WHERE id=$1 AND team_id=$2`, cycle, teamID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInvalid
		}
		if err != nil {
			return err
		}
	}
	if err := set(`cycle_id=NULLIF($2,'')`, cycle); err != nil {
		return err
	}
	return note("cycle", map[string]any{"to": name})
}
