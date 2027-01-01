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

// SpaceTeamCycle is a stretch of one or more weeks that a team plans its work in.
type SpaceTeamCycle struct {
	ID           string     `json:"id"`
	TeamID       string     `json:"team_id"`
	Number       int        `json:"number"`
	Name         string     `json:"name"`
	Description  string     `json:"description"`
	StartsOn     string     `json:"starts_on"`
	EndsOn       string     `json:"ends_on"`
	TaskCount    int        `json:"task_count"`
	StartedCount int        `json:"started_count"`
	DoneCount    int        `json:"done_count"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
}

type SpaceTeamCycleInput struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	// EndsOn moves the last day of a cycle that isn't over, and every cycle after it along.
	EndsOn *string `json:"ends_on"`
}

// upcomingCycles is how many cycles after the current one are ready to plan.
const upcomingCycles = 2

// SpaceTeamCycles are those of one team when it is named, and otherwise of every team that the person sees.
func (db *Database) SpaceTeamCycles(ctx context.Context, userID, spaceID, teamID string) ([]SpaceTeamCycle, error) {
	items := []SpaceTeamCycle{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := namedTeamTx(ctx, tx, userID, spaceID, teamID)
		if err != nil {
			return err
		}
		if items, err = teamCyclesTx(ctx, tx, `c.space_id=$1 AND permit_sees($2,'team',c.team_id) AND ($3='' OR c.team_id=$3)`, spaceID, userID, teamID); err != nil {
			return err
		}
		teamIDs := make([]string, 0, len(items))
		for _, item := range items {
			teamIDs = append(teamIDs, item.TeamID)
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "team", teamIDs)
	})
	return items, err
}

func teamCyclesTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]SpaceTeamCycle, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.team_id,c.number,c.name,c.description,to_char(c.starts_on,'YYYY-MM-DD'),to_char(c.ends_on,'YYYY-MM-DD'),c.completed_at,
			CASE WHEN c.completed_at IS NULL THEN work.tasks ELSE GREATEST(c.closed_tasks,work.tasks) END,work.started,
			CASE WHEN c.completed_at IS NULL THEN work.done ELSE GREATEST(c.closed_done,work.done) END
		FROM space_team_cycles c CROSS JOIN LATERAL (SELECT count(*) AS tasks,count(*) FILTER (WHERE t.status IN ('in_progress','in_review')) AS started,
			count(*) FILTER (WHERE t.status='done') AS done FROM space_tasks t
			WHERE t.cycle_id=c.id AND t.archived_at IS NULL AND t.status<>'canceled') work
		WHERE `+where+` ORDER BY c.team_id,c.number DESC LIMIT 1000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceTeamCycle{}
	for rows.Next() {
		var item SpaceTeamCycle
		if err := rows.Scan(&item.ID, &item.TeamID, &item.Number, &item.Name, &item.Description, &item.StartsOn, &item.EndsOn, &item.CompletedAt,
			&item.TaskCount, &item.StartedCount, &item.DoneCount); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (db *Database) UpdateSpaceTeamCycle(ctx context.Context, userID, spaceID, cycleID string, input SpaceTeamCycleInput) (*SpaceTeamCycle, error) {
	var out SpaceTeamCycle
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		found, err := teamCyclesTx(ctx, tx, `c.space_id=$1 AND c.id=$2 AND permit_sees($3,'team',c.team_id)`, spaceID, cycleID, userID)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return ErrSpaceNotFound
		}
		out = found[0]
		if input.Name != nil {
			out.Name = strings.Join(strings.Fields(*input.Name), " ")
		}
		if input.Description != nil {
			out.Description = strings.TrimSpace(*input.Description)
		}
		if utf8.RuneCountInString(out.Name) > 80 || utf8.RuneCountInString(out.Description) > 2000 {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_team_cycles SET name=$2,description=$3 WHERE id=$1`, cycleID, out.Name, out.Description); err != nil {
			return err
		}
		if input.EndsOn != nil {
			if err := requireTeamAdminTx(ctx, tx, out.TeamID, userID); err != nil {
				return err
			}
			if err := endCycleOnTx(ctx, tx, out, *input.EndsOn); err != nil {
				return err
			}
			out.EndsOn = *input.EndsOn
		}
		return recordCyclesEventTx(ctx, tx, spaceID, userID, out.TeamID)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func recordCyclesEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, teamID string) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "team_cycle.updated", teamID, map[string]any{"team_id": teamID})
	return err
}

type cycleRule struct {
	spaceID, teamID, zone string
	weeks, weekday        int
}

func (rule cycleRule) today(now time.Time) time.Time {
	location := time.UTC
	if loaded, err := time.LoadLocation(rule.zone); rule.zone != "" && err == nil {
		location = loaded
	}
	here := now.In(location)
	return time.Date(here.Year(), here.Month(), here.Day(), 0, 0, 0, 0, time.UTC)
}

// firstDay is the newest day the team's cycles may begin on.
func (rule cycleRule) firstDay(today time.Time) time.Time {
	return today.AddDate(0, 0, -((int(today.Weekday()) - rule.weekday + 7) % 7))
}

// turnCyclesTx ends the cycles of a team that are over, moves what was left in them on, and makes the next ones.
func turnCyclesTx(ctx context.Context, tx *sql.Tx, rule cycleRule, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "team-cycles:"+rule.teamID); err != nil {
		return err
	}
	today := rule.today(now)
	day := today.Format(time.DateOnly)
	changed := false
	var number int
	var last sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(number),0),max(ends_on)::timestamp FROM space_team_cycles WHERE team_id=$1`, rule.teamID).Scan(&number, &last); err != nil {
		return err
	}
	var ahead int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_team_cycles WHERE team_id=$1 AND starts_on>$2::date`, rule.teamID, day).Scan(&ahead); err != nil {
		return err
	}
	start := rule.firstDay(today)
	if last.Valid {
		if next := last.Time.AddDate(0, 0, 1); next.After(start) || next.Equal(start) {
			start = time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, time.UTC)
		}
	}
	for ahead < upcomingCycles {
		end := start.AddDate(0, 0, 7*rule.weeks-1)
		number++
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_team_cycles(id,team_id,space_id,number,starts_on,ends_on) VALUES($1,$2,$3,$4,$5::date,$6::date)`,
			"team_cycle_"+uuid.NewString(), rule.teamID, rule.spaceID, number, start.Format(time.DateOnly), end.Format(time.DateOnly)); err != nil {
			return err
		}
		if start.After(today) {
			ahead++
		}
		start = end.AddDate(0, 0, 1)
		changed = true
	}
	over, err := idsTx(ctx, tx, `SELECT id FROM space_team_cycles WHERE team_id=$1 AND completed_at IS NULL AND ends_on<$2::date ORDER BY number`, rule.teamID, day)
	if err != nil {
		return err
	}
	for _, id := range over {
		if err := endCycleTx(ctx, tx, rule.teamID, id, day); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return recordCyclesEventTx(ctx, tx, rule.spaceID, "", rule.teamID)
}

func endCycleTx(ctx context.Context, tx *sql.Tx, teamID, cycleID, day string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE space_team_cycles c SET completed_at=now(),
		closed_tasks=(SELECT count(*) FROM space_tasks t WHERE t.cycle_id=c.id AND t.archived_at IS NULL AND t.status<>'canceled'),
		closed_done=(SELECT count(*) FROM space_tasks t WHERE t.cycle_id=c.id AND t.archived_at IS NULL AND t.status='done') WHERE c.id=$1`, cycleID); err != nil {
		return err
	}
	moved, err := idsTx(ctx, tx, `UPDATE space_tasks SET cycle_id=(SELECT id FROM space_team_cycles WHERE team_id=$2 AND ends_on>=$3::date ORDER BY number LIMIT 1),
		revision=revision+1,updated_at=now() WHERE cycle_id=$1 AND archived_at IS NULL AND status NOT IN ('done','canceled') RETURNING id`, cycleID, teamID, day)
	if err != nil {
		return err
	}
	for _, id := range moved {
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_tasks WHERE id=$1`, id).Scan(&spaceID); err != nil {
			return err
		}
		task, err := spaceTaskRowForEventTx(ctx, tx, spaceID, id)
		if err != nil {
			return err
		}
		if err := recordTaskEventTx(ctx, tx, spaceID, "", "task.updated", task); err != nil {
			return err
		}
	}
	return nil
}

// joinCycleTx puts a task that was started or finished outside a cycle in the current one, where its team wants that.
func joinCycleTx(ctx context.Context, tx *sql.Tx, taskID, teamID string, note func(string, map[string]any) error) error {
	rule, err := cycleRuleTx(ctx, tx, teamID)
	if err != nil || rule.weeks == 0 {
		return err
	}
	var name string
	err = tx.QueryRowContext(ctx, `UPDATE space_tasks t SET cycle_id=c.id FROM space_teams s, space_team_cycles c
		WHERE t.id=$1 AND t.cycle_id IS NULL AND s.id=t.team_id AND c.team_id=t.team_id
			AND ((s.cycle_started AND t.status IN ('in_progress','in_review')) OR (s.cycle_done AND t.status='done'))
			AND c.completed_at IS NULL AND c.starts_on<=$2::date AND c.ends_on>=$2::date
		RETURNING COALESCE(NULLIF(c.name,''),'Cycle '||c.number)`, taskID, rule.today(time.Now()).Format(time.DateOnly)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return note("cycle", map[string]any{"to": name})
}

func cycleRuleTx(ctx context.Context, tx *sql.Tx, teamID string) (cycleRule, error) {
	rule := cycleRule{teamID: teamID}
	err := tx.QueryRowContext(ctx, `SELECT space_id,cycle_weeks,cycle_weekday,time_zone FROM space_teams WHERE id=$1`, teamID).
		Scan(&rule.spaceID, &rule.weeks, &rule.weekday, &rule.zone)
	if errors.Is(err, sql.ErrNoRows) {
		return rule, nil
	}
	return rule, err
}

// startCyclesTx follows a change of a team's cycles: it makes the first ones, plans the coming ones anew when their
// length or day changed, and drops the coming ones when the team stops using cycles.
func startCyclesTx(ctx context.Context, tx *sql.Tx, teamID string, now time.Time) error {
	rule, err := cycleRuleTx(ctx, tx, teamID)
	if err != nil {
		return err
	}
	day := rule.today(now).Format(time.DateOnly)
	if rule.weeks == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_team_cycles WHERE team_id=$1 AND starts_on>$2::date`, teamID, day); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE space_team_cycles c SET completed_at=COALESCE(completed_at,now()),ends_on=LEAST(ends_on,GREATEST(starts_on,$2::date)),
			closed_tasks=(SELECT count(*) FROM space_tasks t WHERE t.cycle_id=c.id AND t.archived_at IS NULL AND t.status<>'canceled'),
			closed_done=(SELECT count(*) FROM space_tasks t WHERE t.cycle_id=c.id AND t.archived_at IS NULL AND t.status='done')
			WHERE c.team_id=$1 AND c.completed_at IS NULL`, teamID, day)
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_team_cycles c WHERE c.team_id=$1 AND c.starts_on>$2::date
		AND NOT EXISTS(SELECT 1 FROM space_tasks t WHERE t.cycle_id=c.id)`, teamID, day); err != nil {
		return err
	}
	return turnCyclesTx(ctx, tx, rule, now)
}

// TurnTeamCycles keeps every team's cycles going. It answers how many teams it looked at.
func (db *Database) TurnTeamCycles(ctx context.Context, now time.Time) (int, error) {
	turned := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// A team needs a turn when a cycle of its own is over, or when too few are ready to plan.
		teams, err := idsTx(ctx, tx, `SELECT t.id FROM space_teams t
			WHERE t.archived_at IS NULL AND t.cycle_weeks>0 AND (EXISTS(SELECT 1 FROM space_team_cycles c WHERE c.team_id=t.id AND c.completed_at IS NULL AND c.ends_on<=$1::date)
				OR (SELECT count(*) FROM space_team_cycles c WHERE c.team_id=t.id AND c.starts_on>=$1::date)<$2) ORDER BY t.id LIMIT 1000`,
			now.UTC().Format(time.DateOnly), upcomingCycles)
		if err != nil {
			return err
		}
		for _, teamID := range teams {
			rule, err := cycleRuleTx(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if err := turnCyclesTx(ctx, tx, rule, now); err != nil {
				return err
			}
			turned++
		}
		return nil
	})
	return turned, err
}
