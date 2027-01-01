package db

import (
	"context"
	"database/sql"
	"time"
)

// SpaceTeamCycleDay is how a cycle stood when a day was over.
type SpaceTeamCycleDay struct {
	Day     string `json:"day"`
	Tasks   int    `json:"tasks"`
	Started int    `json:"started"`
	Done    int    `json:"done"`
}

// SpaceTeamCycleDays tells how a cycle went, day by day, until today or its end. It reads when its tasks came in, were
// started and were finished.
func (db *Database) SpaceTeamCycleDays(ctx context.Context, userID, spaceID, cycleID string) ([]SpaceTeamCycleDay, error) {
	items := []SpaceTeamCycleDay{}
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
		cycle := found[0]
		rule, err := cycleRuleTx(ctx, tx, cycle.TeamID)
		if err != nil {
			return err
		}
		zone := rule.zone
		if zone == "" {
			zone = "UTC"
		}
		rows, err := tx.QueryContext(ctx, `WITH work AS (
				SELECT (joined AT TIME ZONE $2)::date AS joined,
					(COALESCE(begun,CASE WHEN status IN ('in_progress','in_review') THEN joined END) AT TIME ZONE $2)::date AS started,
					(CASE WHEN status='done' THEN COALESCE(completed_at,updated_at) END AT TIME ZONE $2)::date AS done
				FROM (SELECT t.status,t.completed_at,t.updated_at,
						COALESCE((SELECT max(h.created_at) FROM history h WHERE h.task_id=t.id AND h.kind='cycle'),t.created_at) AS joined,
						(SELECT min(h.created_at) FROM history h WHERE h.task_id=t.id AND h.kind='status' AND h.data->>'to' IN ('in_progress','in_review')) AS begun
					FROM space_tasks t WHERE t.cycle_id=$1 AND t.status<>'canceled' AND ($5 OR t.archived_at IS NULL)) t)
			SELECT to_char(d.day,'YYYY-MM-DD'),count(w.joined) FILTER (WHERE w.joined<=d.day OR w.done<=d.day),
				count(*) FILTER (WHERE w.started<=d.day OR w.done<=d.day),count(*) FILTER (WHERE w.done<=d.day)
			FROM generate_series($3::date::timestamp,LEAST($4::date,$6::date)::timestamp,interval '1 day') AS d(day) LEFT JOIN work w ON true GROUP BY d.day ORDER BY d.day`,
			cycleID, zone, cycle.StartsOn, cycle.EndsOn, cycle.CompletedAt != nil, rule.today(time.Now()).Format(time.DateOnly))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTeamCycleDay
			if err := rows.Scan(&item.Day, &item.Tasks, &item.Started, &item.Done); err != nil {
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// What was left when the cycle ended moved on to the next one, and was part of this one until then.
		if last := len(items) - 1; cycle.CompletedAt != nil && last >= 0 {
			if left := cycle.TaskCount - items[last].Tasks; left > 0 {
				for at := range items {
					items[at].Tasks += left
				}
			}
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "team", []string{cycle.TeamID})
	})
	return items, err
}

// lastCycleDay is the latest a cycle may end, counted from its first day.
const lastCycleDay = 7*12 - 1

// endCycleOnTx moves the last day of a cycle that isn't over. The ones after it move along, so that they still follow each other.
func endCycleOnTx(ctx context.Context, tx *sql.Tx, cycle SpaceTeamCycle, day string) error {
	end, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ErrSpaceInvalid
	}
	start, err := time.Parse(time.DateOnly, cycle.StartsOn)
	if err != nil {
		return err
	}
	before, err := time.Parse(time.DateOnly, cycle.EndsOn)
	if err != nil {
		return err
	}
	rule, err := cycleRuleTx(ctx, tx, cycle.TeamID)
	if err != nil {
		return err
	}
	if cycle.CompletedAt != nil || end.Before(start) || end.Before(rule.today(time.Now())) || end.After(start.AddDate(0, 0, lastCycleDay)) {
		return ErrSpaceInvalid
	}
	shift := int(end.Sub(before).Hours() / 24)
	if shift == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "team-cycles:"+cycle.TeamID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_team_cycles SET ends_on=$2::date WHERE id=$1`, cycle.ID, day); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE space_team_cycles SET starts_on=starts_on+$3::int,ends_on=ends_on+$3::int WHERE team_id=$1 AND number>$2`,
		cycle.TeamID, cycle.Number, shift)
	return err
}
