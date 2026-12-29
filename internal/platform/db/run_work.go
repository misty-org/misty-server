package db

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// workOf says how the runs of a chat or a job are found: by the column of owner_runs that names it. A Bot's job is named
// like its run, and an exchange names the runs on both of its ends.
type workOf string

const (
	workOfChat workOf = "session_id"
	workOfRun  workOf = "id"
)

// ownWorkSQL keeps a run that works in some Spaces from a chat or a job in which another Space was read. id names it in
// the query around, where $1 is the owner. The two arguments of runWorkArgs come at from. A run always sees its own work.
func (of workOf) ownWorkSQL(id, spaces, family string) string {
	return ` AND (` + spaces + `::text[] IS NULL OR NOT EXISTS (SELECT 1 FROM owner_runs r JOIN owner_run_sources s ON s.root_run_id=r.root_run_id
		WHERE r.owner_user_id=$1 AND r.` + string(of) + `=` + id + ` AND r.root_run_id<>` + family + `
			AND s.space_id<>'' AND NOT s.space_id=ANY(` + spaces + `)))`
}

// runWorkArgs are the Spaces of the run behind a request, NULL for all of them, and its family.
func runWorkArgs(ctx context.Context) (spaces any, family string) {
	return textArray(runSpaceIDs(ctx)), ofRunFamily(ctx)
}

// runSeesWorkTx refuses a run some chats or jobs when another Space than its own was read in one of them, and notes what
// was read for them otherwise.
func runSeesWorkTx(ctx context.Context, tx *sql.Tx, of workOf, ids ...string) error {
	if runAccessFrom(ctx) == nil || len(ids) == 0 {
		return nil
	}
	spaces, family := runWorkArgs(ctx)
	var sees bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*)=cardinality($2::text[]) FROM unnest($2::text[]) AS work(id)
		WHERE true`+of.ownWorkSQL("work.id", "$3", "$4"), runAccessFrom(ctx).run.OwnerUserID, pq.Array(ids), spaces, family).Scan(&sees); err != nil {
		return err
	}
	if !sees {
		return ErrOwnerSyncNotFound
	}
	return noteRunWorkTx(ctx, tx, of, ids)
}

// noteRunWorkTx gives a run what was read for the chats or jobs it was just shown, so that telling it through one of
// them doesn't get around what a Space says about sharing it. It does nothing for people.
func noteRunWorkTx(ctx context.Context, tx *sql.Tx, of workOf, ids []string) error {
	access := runAccessFrom(ctx)
	if access == nil || len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private,source_kind)
		SELECT $1,s.space_id,s.page,s.place,bool_or(s.private),max(s.source_kind)
		FROM owner_runs r JOIN owner_run_sources s ON s.root_run_id=r.root_run_id
		WHERE r.owner_user_id=$2 AND r.`+string(of)+`=ANY($3) AND r.root_run_id<>$1
		GROUP BY s.space_id,s.page,s.place ORDER BY s.space_id,s.page,s.place`+noteSourceSQL,
		access.run.RootRunID, access.run.OwnerUserID, pq.Array(ids))
	return err
}
