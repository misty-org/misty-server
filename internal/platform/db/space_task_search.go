package db

import (
	"cmp"
	"context"
	"database/sql"
	"github.com/lib/pq"
	"strings"
	"unicode/utf8"
)

type SpaceTaskSearchHit struct {
	Task    SpaceTaskSummary `json:"task"`
	Excerpt string           `json:"excerpt"`
	Where   string           `json:"where"`
}

func likePattern(words string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(words)
	return "%" + escaped + "%"
}

// SearchSpaceTasks looks in one team when it is named, and otherwise in every team that the person sees.
func (db *Database) SearchSpaceTasks(ctx context.Context, userID, spaceID, teamID, query string) ([]SpaceTaskSearchHit, error) {
	words := strings.TrimSpace(query)
	out := []SpaceTaskSearchHit{}
	if utf8.RuneCountInString(words) < 2 || utf8.RuneCountInString(words) > 200 {
		return out, nil
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := namedTeamTx(ctx, tx, userID, spaceID, teamID); err != nil {
			return err
		}
		hidden, err := hiddenTeamsTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		pattern := likePattern(words)
		key := strings.ToUpper(words)
		rows, err := tx.QueryContext(ctx, `SELECT `+taskSummaryColumns+`,
				CASE WHEN t.title ILIKE $2 OR (team.key||'-'||t.number)=$3 THEN 'title' WHEN t.description ILIKE $2 THEN 'description' ELSE 'comment' END,
				CASE WHEN t.title ILIKE $2 OR (team.key||'-'||t.number)=$3 THEN '' WHEN t.description ILIKE $2 THEN left(t.description,400)
					ELSE COALESCE((SELECT left(c.body,400) FROM comments c WHERE c.task_id=t.id AND c.body ILIKE $2 ORDER BY c.created_at DESC LIMIT 1),'') END
			FROM space_tasks t JOIN space_teams team ON team.id=t.team_id
			WHERE t.space_id=$1 AND t.archived_at IS NULL AND team.archived_at IS NULL AND NOT (t.team_id=ANY($4)) AND ($5='' OR t.team_id=$5) AND (
				t.title ILIKE $2 OR t.description ILIKE $2 OR (team.key||'-'||t.number)=$3
				OR EXISTS(SELECT 1 FROM comments c WHERE c.task_id=t.id AND c.body ILIKE $2))
			ORDER BY ((team.key||'-'||t.number)=$3) DESC,(t.title ILIKE $2) DESC,t.updated_at DESC LIMIT 25`, spaceID, pattern, key, pq.Array(hiddenList(hidden)), teamID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hit SpaceTaskSearchHit
			if err := scanTaskSummary(rows, &hit.Task, &hit.Where, &hit.Excerpt); err != nil {
				return err
			}
			out = append(out, hit)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		taskIDs := make([]string, 0, len(out))
		for _, hit := range out {
			taskIDs = append(taskIDs, hit.Task.ID)
		}
		return noteRunTasksTx(ctx, tx, spaceID, taskIDs)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
