package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
)

// RunAccess is what one request made with a run's pass may see. It travels in the request's context, so that every
// query leaves out the places the documents hold back, wherever it is written.
type RunAccess struct {
	run      *OwnerRun
	hidden   []string
	approval string
}

// NewRunAccess is what a request about the run itself may see, with no page's document behind it.
func NewRunAccess(run *OwnerRun) *RunAccess { return &RunAccess{run: run} }

type runAccessKey struct{}

func WithRunAccess(ctx context.Context, access *RunAccess) context.Context {
	return context.WithValue(ctx, runAccessKey{}, access)
}

func runAccessFrom(ctx context.Context) *RunAccess {
	access, _ := ctx.Value(runAccessKey{}).(*RunAccess)
	return access
}

// agentKey names an agent across its runs: a Bot by itself, and any other agent by its chat. It is empty for a person.
func agentKey(ctx context.Context) string {
	access := runAccessFrom(ctx)
	switch {
	case access == nil:
		return ""
	case access.run.BotID != "":
		return "bot:" + access.run.BotID
	default:
		return "chat:" + cmp.Or(access.run.SessionID, access.run.RootRunID)
	}
}

// runHides says what misty_run_hides does in the database.
func runHides(ctx context.Context, userID, kind, placeID string) bool {
	access := runAccessFrom(ctx)
	return access != nil && access.run.OwnerUserID == userID && slices.Contains(access.hidden, kind+":"+placeID)
}

// settings adds what misty_run_hides reads.
func (a *RunAccess) settings(settings map[string]string) (map[string]string, error) {
	hidden, err := json.Marshal(append([]string{}, a.hidden...))
	if err != nil {
		return nil, err
	}
	settings = maps.Clone(settings)
	settings["app.run_owner"], settings["app.run_hidden"] = a.run.OwnerUserID, string(hidden)
	return settings, nil
}

// hiddenPlacesTx lists the places the documents of some Spaces, and the owner's own, keep from an agent: whatever it may
// not read without asking, and on the request's page whatever its rule holds back. shown are places the owner just
// said yes to.
func hiddenPlacesTx(ctx context.Context, tx *sql.Tx, userID string, spaceIDs []string, page, rule string, shown []string) ([]string, error) {
	hidden := []string{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var pageID string
		var raw []byte
		if err := rows.Scan(&pageID, &raw); err != nil {
			return err
		}
		found, _ := agentrules.FindPage(pageID)
		rules, err := found.Parse(raw, true)
		if err != nil {
			return err
		}
		hidden = append(hidden, rules.Kept(agentrules.Read)...)
		if pageID == page {
			hidden = append(hidden, rules.Kept(rule)...)
		}
		return nil
	}, `SELECT page,rules FROM permissions WHERE space_id=ANY($1) AND rules->'places'<>'{}'::jsonb
		UNION ALL SELECT d.page,d.rules FROM permissions d
		WHERE d.owner_user_id=$2 AND d.signature<>'' AND d.rules->'places'<>'{}'::jsonb`,
		pq.Array(spaceIDs), userID)
	if err != nil {
		return nil, err
	}
	slices.Sort(hidden)
	return slices.DeleteFunc(slices.Compact(hidden), func(key string) bool { return slices.Contains(shown, key) }), nil
}

// runSpacesTx are the Spaces a run may work in: those it was given that its owner is still in.
func runSpacesTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) ([]string, error) {
	spaceIDs, err := idsTx(ctx, tx, `SELECT space_id FROM space_members WHERE user_id=$1 ORDER BY space_id`, run.OwnerUserID)
	return slices.DeleteFunc(spaceIDs, func(id string) bool { return !run.AllowsSpace(id) }), err
}

// What notes several sources sorts them, so two calls of one family that note the same ones never wait for each other.
const noteSourceSQL = ` ON CONFLICT (root_run_id,space_id,page,place) DO UPDATE SET private=owner_run_sources.private OR EXCLUDED.private`

// NoteRunOutside records outside text read by a run family (such as a teammate's shared chat or workspace)
// so the server enforces OutsideText rules on subsequent calls.
func (db *Database) NoteRunOutside(ctx context.Context, rootRunID string) error {
	if strings.TrimSpace(rootRunID) == "" {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		return noteRunOutsideTx(ctx, tx, rootRunID, nil, true)
	})
}

// noteRunOutsideTx records web or other outside text read by a run family so starting more agents asks the owner.
func noteRunOutsideTx(ctx context.Context, tx *sql.Tx, rootRunID string, sources []string, outsideText bool) error {
	cleaned := []string{}
	for _, raw := range sources {
		label := clipText(strings.TrimSpace(strings.ReplaceAll(raw, "\x00", "")), 256)
		if label == "" || slices.Contains(cleaned, label) {
			continue
		}
		cleaned = append(cleaned, label)
		if len(cleaned) >= 50 {
			break
		}
	}
	if len(cleaned) > 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private,source_kind)
			SELECT $1,'','web',p.label,false,'web' FROM unnest($2::text[]) AS p(label) ORDER BY p.label
			ON CONFLICT (root_run_id,space_id,page,place) DO NOTHING`, rootRunID, pq.Array(cleaned))
		return err
	}
	if !outsideText {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private,source_kind)
		VALUES($1,'','outside','',false,'outside') ON CONFLICT (root_run_id,space_id,page,place) DO NOTHING`, rootRunID)
	return err
}

// noteRunPlacesTx remembers which channels, teams or pages a run was just shown, and whether they are private. It does
// nothing for people.
func noteRunPlacesTx(ctx context.Context, tx *sql.Tx, spaceID, kind string, ids []string) error {
	access := runAccessFrom(ctx)
	if access == nil || len(ids) == 0 {
		return nil
	}
	pages := map[string]string{"channel": agentrules.Social, "team": agentrules.Tasks, "page": agentrules.Library, "workspace": agentrules.Work}
	_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private)
		SELECT DISTINCT $1,$2,$3,$4||':'||p.id,NOT misty_open_place($4,p.id) FROM unnest($5::text[]) AS p(id) WHERE p.id<>'' ORDER BY 4`+noteSourceSQL,
		access.run.RootRunID, spaceID, pages[kind], kind, pq.Array(ids))
	return err
}

// noteRunTasksTx remembers the teams of some tasks a run was shown.
func noteRunTasksTx(ctx context.Context, tx *sql.Tx, spaceID string, taskIDs []string) error {
	return noteRunTeamsTx(ctx, tx, spaceID, `SELECT DISTINCT team_id FROM space_tasks WHERE space_id=$1 AND id=ANY($2)`, taskIDs)
}

// noteRunProjectsTx remembers the teams of some projects a run was shown.
func noteRunProjectsTx(ctx context.Context, tx *sql.Tx, spaceID string, projectIDs []string) error {
	return noteRunTeamsTx(ctx, tx, spaceID, `SELECT DISTINCT team_id FROM space_project_teams WHERE space_id=$1 AND project_id=ANY($2)`, projectIDs)
}

func noteRunTeamsTx(ctx context.Context, tx *sql.Tx, spaceID, teamsOf string, ids []string) error {
	if runAccessFrom(ctx) == nil || len(ids) == 0 {
		return nil
	}
	teamIDs, err := idsTx(ctx, tx, teamsOf, spaceID, pq.Array(ids))
	if err != nil {
		return err
	}
	return noteRunPlacesTx(ctx, tx, spaceID, "team", teamIDs)
}

// runReadsPageTx holds for people, and for a run that may read a Space's page without asking and has read its document.
func runReadsPageTx(ctx context.Context, tx *sql.Tx, spaceID, pageID string) (bool, error) {
	access := runAccessFrom(ctx)
	if access == nil {
		return true, nil
	}
	if !access.run.AllowsSpace(spaceID) {
		return false, nil
	}
	page, _ := agentrules.FindPage(pageID)
	space, err := documentSpaceTx(ctx, tx, spaceID)
	if err != nil {
		return false, err
	}
	doc, err := permissionDocumentTx(ctx, tx, access.run.OwnerUserID, space, page)
	if err != nil {
		return false, err
	}
	read, err := runReadDocumentTx(ctx, tx, access.run.ID, doc.PermissionDocument)
	if err != nil || !read {
		return false, err
	}
	choice := agentrules.Yes
	for _, rules := range doc.rules {
		choice = agentrules.Strictest(choice, rules.For(agentrules.Read, nil))
	}
	return choice == agentrules.Yes, nil
}

func runReadDocumentTx(ctx context.Context, tx *sql.Tx, runID string, doc PermissionDocument) (bool, error) {
	var read bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_run_documents WHERE run_id=$1 AND space_id=$2 AND page=$3 AND version=$4)`,
		runID, doc.SpaceID, doc.Page, doc.Version).Scan(&read)
	return read, err
}

// runAssignedTasksTx leaves a run only the tasks of Spaces whose Tasks it may read.
func runAssignedTasksTx(ctx context.Context, tx *sql.Tx, tasks []CalendarSpaceTaskDue) ([]CalendarSpaceTaskDue, error) {
	if runAccessFrom(ctx) == nil {
		return tasks, nil
	}
	readable, kept := map[string]bool{}, []CalendarSpaceTaskDue{}
	for _, task := range tasks {
		reads, asked := readable[task.SpaceID]
		if !asked {
			var err error
			if reads, err = runReadsPageTx(ctx, tx, task.SpaceID, agentrules.Tasks); err != nil {
				return nil, err
			}
			readable[task.SpaceID] = reads
		}
		if !reads {
			continue
		}
		if err := noteRunPlacesTx(ctx, tx, task.SpaceID, "team", []string{task.TeamID}); err != nil {
			return nil, err
		}
		kept = append(kept, task)
	}
	return kept, nil
}

func noteRunHitsTx(ctx context.Context, tx *sql.Tx, hits []MemoryHit) error {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.ID)
	}
	return noteRunMemoryTx(ctx, tx, ids)
}

// noteRunMemoryTx remembers which Spaces some facts and How-tos a run was shown came from, so knowing something from
// memory doesn't get around what that Space says about sharing it.
func noteRunMemoryTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	access := runAccessFrom(ctx)
	if access == nil || len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `WITH found AS (
			SELECT COALESCE(c.space_id,t.space_id,a.space_id) AS space_id,s.kind,s.place_id
				FROM memory_fact_sources s
				LEFT JOIN space_conversations c ON s.kind='channel' AND c.id=s.place_id
				LEFT JOIN space_teams t ON s.kind='team' AND t.id=s.place_id
				LEFT JOIN space_artifacts a ON s.kind='page' AND a.id=s.place_id
				WHERE s.fact_id=ANY($2) AND s.kind IN ('channel','team','page')
			UNION SELECT space_id,'','' FROM memory_facts WHERE id=ANY($2)
			UNION SELECT space_id,'','' FROM memory_files WHERE id=ANY($2))
		INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private)
		SELECT DISTINCT $1,f.space_id,CASE f.kind WHEN 'channel' THEN 'social' WHEN 'team' THEN 'tasks' WHEN 'page' THEN 'library' ELSE 'memory' END,
			CASE WHEN f.kind='' THEN '' ELSE f.kind||':'||f.place_id END,f.kind<>'' AND NOT misty_open_place(f.kind,f.place_id)
		FROM found f WHERE COALESCE(f.space_id,'')<>'' ORDER BY 2,3,4`+noteSourceSQL, access.run.RootRunID, pq.Array(ids))
	return err
}
