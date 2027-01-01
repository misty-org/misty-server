package db

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
)

// RunRequest is something a run wants to do.
type RunRequest struct {
	// Tool is the name of the app's tool behind it, which says what the call is like.
	Tool       string
	Page, Rule string
	SpaceID    string
	// Audience is who sees what comes of it. Empty is what the tool says.
	Audience string
	// Places are the things it is about, by kind: channel, message, team, task, project, comment, page or workspace.
	Places map[string][]string
	// Target are the ids in its path. A yes to delete something for good counts for them alone.
	Target []string
	// Approval is the question its owner answered.
	Approval string
	// Shares holds when it opens what it makes to everyone in the Space.
	Shares bool
	// Staging holds for bytes put aside for a later request, which is the change itself.
	Staging bool
	// OutsideText and OutsideSources record web or other external words this run has read.
	OutsideText    bool
	OutsideSources []string
}

type RunDecision struct {
	agentrules.Answer
	Tool      string
	Page      string
	Rule      string
	SpaceID   string
	SpaceName string
	Place     string
	Version   string
	// Kept holds when only the owner can open where it goes.
	Kept bool

	access     *RunAccess
	changeID   int64
	questionID string
}

// RunDecisionError carries a permission refusal returned from inside a write transaction.
type RunDecisionError struct {
	Decision *RunDecision
}

func (e *RunDecisionError) Error() string {
	if e == nil || e.Decision == nil {
		return "run decision refused"
	}
	return e.Decision.Reason
}

// Context lets the queries behind an allowed request leave out what the permits hold back.
func (d *RunDecision) Context(ctx context.Context) context.Context {
	return WithRunAccess(ctx, d.access)
}

// decidedRun is a decision before anything about it is saved.
type decidedRun struct {
	*RunDecision
	call       agentrules.Call
	tool       agentrules.Tool
	docSpaceID string
	places     []string
	reqPageIDs []string
	target     []string
}

// placesOf find the places things are in. A page counts with the notebook around it.
var placesOf = map[string]string{
	"channel": `SELECT 'channel:'||c.id FROM space_conversations c WHERE c.space_id=$1 AND c.id=ANY($2)`,
	"message": `SELECT 'channel:'||m.conversation_id FROM space_messages m WHERE m.space_id=$1 AND m.id=ANY($2) AND m.conversation_id IS NOT NULL`,
	"team":    `SELECT 'team:'||t.id FROM space_teams t WHERE t.space_id=$1 AND t.id=ANY($2)`,
	"task":    `SELECT 'team:'||t.team_id FROM space_tasks t WHERE t.space_id=$1 AND t.id=ANY($2)`,
	"comment": `SELECT 'team:'||t.team_id FROM comments c JOIN space_tasks t ON t.id=c.task_id WHERE t.space_id=$1 AND c.id=ANY($2)`,
	"project": `SELECT 'team:'||w.team_id FROM space_project_teams w WHERE w.space_id=$1 AND w.project_id=ANY($2)`,
	"page": `WITH RECURSIVE anc AS (
		SELECT a.id, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
		FROM space_artifacts a
		WHERE a.space_id=$1 AND a.id=ANY($2)
		UNION ALL
		SELECT p.id, p.page_id, p.parent_artifact_id, p.notebook_id, anc.depth + 1
		FROM anc
		JOIN space_artifacts p ON p.id = COALESCE(anc.page_id, anc.parent_artifact_id, anc.notebook_id)
		WHERE anc.depth < 32
	)
	SELECT DISTINCT 'page:'||around.id
	FROM anc
	CROSS JOIN LATERAL unnest(ARRAY[anc.id, anc.page_id, anc.parent_artifact_id, anc.notebook_id]) AS around(id)
	WHERE around.id IS NOT NULL`,
	"artifact_comment": `WITH RECURSIVE anc AS (
		SELECT a.id, a.page_id, a.parent_artifact_id, a.notebook_id, 0 AS depth
		FROM comments c
		JOIN space_artifacts a ON a.id = c.artifact_id AND a.space_id = c.space_id
		WHERE c.space_id=$1 AND c.id=ANY($2) AND c.deleted_at IS NULL
		UNION ALL
		SELECT p.id, p.page_id, p.parent_artifact_id, p.notebook_id, anc.depth + 1
		FROM anc
		JOIN space_artifacts p ON p.id = COALESCE(anc.page_id, anc.parent_artifact_id, anc.notebook_id)
		WHERE anc.depth < 32
	)
	SELECT DISTINCT 'page:'||around.id
	FROM anc
	CROSS JOIN LATERAL unnest(ARRAY[anc.id, anc.page_id, anc.parent_artifact_id, anc.notebook_id]) AS around(id)
	WHERE around.id IS NOT NULL`,
	"workspace": `SELECT 'workspace:'||w.id FROM space_shared_workspaces w WHERE w.space_id=$1 AND w.id=ANY($2)`,
}

func runPlacesTx(ctx context.Context, tx *sql.Tx, spaceID string, about map[string][]string) ([]string, error) {
	places := []string{}
	for kind, ids := range about {
		query, known := placesOf[kind]
		if !known {
			return nil, ErrOwnerSyncInvalid
		}
		found, err := idsTx(ctx, tx, query, spaceID, pq.Array(ids))
		if err != nil {
			return nil, err
		}
		places = append(places, found...)
	}
	slices.Sort(places)
	return slices.Compact(places), nil
}

// runSourcesTx is what a run's family has read, with what the permits say now about taking it elsewhere.
func runSourcesTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) ([]agentrules.Source, bool, error) {
	type source struct {
		agentrules.Source
		place      string
		sourceKind string
	}
	read := []source{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item source
		err := rows.Scan(&item.SpaceID, &item.SpaceName, &item.Page, &item.place, &item.Private, &item.sourceKind)
		read = append(read, item)
		return err
	}, `SELECT r.space_id,COALESCE(s.name,''),r.page,r.place,r.private,r.source_kind FROM owner_run_sources r LEFT JOIN spaces s ON s.id=r.space_id
		WHERE r.root_run_id=$1 ORDER BY r.space_id,r.page,r.place`, run.RootRunID); err != nil {
		return nil, false, err
	}
	rules := map[string][]agentrules.Rules{}
	out := make([]agentrules.Source, 0, len(read))
	outsideText := false
	for _, item := range read {
		if item.sourceKind == "web" || item.sourceKind == "outside" {
			outsideText = true
			continue
		}
		if item.SpaceID != "" {
			outsideText = true
		}
		key := item.SpaceID + " " + item.Page
		if rules[key] == nil {
			page, known := agentrules.FindPage(item.Page)
			if !known {
				return nil, false, ErrOwnerSyncInvalid
			}
			own, err := ownRulesTx(ctx, tx, run.OwnerUserID, page)
			if err != nil {
				return nil, false, err
			}
			rules[key] = []agentrules.Rules{own.Rules}
			if item.SpaceID != "" {
				shared, err := spaceRulesTx(ctx, tx, item.SpaceID, page)
				if err != nil {
					return nil, false, err
				}
				rules[key] = append(rules[key], shared.Rules)
			}
		}
		item.Share = agentrules.Yes
		for _, said := range rules[key] {
			item.Share = agentrules.Strictest(item.Share, said.Sharing(item.place))
		}
		out = append(out, item.Source)
	}
	return out, outsideText, nil
}

// reaches says who sees what comes of a call.
func reaches(tool agentrules.Tool, page agentrules.Page) string {
	switch {
	case page.Space && (tool.Speaks || tool.Rule != agentrules.Read):
		return agentrules.Space
	case tool.Speaks:
		return agentrules.Outside
	default:
		return agentrules.Owner
	}
}

// keptPrivateTx holds for what changes in the Library where nobody but the owner can open it: their private pages and
// notebooks, and a new file or page, which starts private outside a shared notebook.
func keptPrivateTx(ctx context.Context, tx *sql.Tx, tool agentrules.Tool, req RunRequest) (bool, error) {
	if tool.Page != agentrules.Library || tool.Speaks || req.Shares || tool.Rule == agentrules.Read {
		return false, nil
	}
	pages := 0
	for kind, ids := range req.Places {
		if kind != "page" && len(ids) > 0 {
			return false, nil
		}
		pages += len(ids)
	}
	if pages == 0 {
		return tool.Rule == "create", nil
	}
	var kept bool
	err := tx.QueryRowContext(ctx, `SELECT bool_and(a.id IS NOT NULL AND NOT permit_open('page',asked.id))
		FROM unnest($2::text[]) AS asked(id) LEFT JOIN space_artifacts a ON a.id=asked.id AND a.space_id=$1`,
		req.SpaceID, pq.Array(req.Places["page"])).Scan(&kept)
	return kept, err
}

// decideRunTx puts together everything one decision depends on. Every way in uses it.
//
// When it keeps what it decides, a change waits for the owner's other changes to that page of that Space, so agents
// working at once can't get past the hourly limit together. Nothing else waits.
func decideRunTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, req RunRequest, keeps bool) (*decidedRun, error) {
	if req.Tool == "" && req.Page == "" && req.Rule == "" && (req.OutsideText || len(req.OutsideSources) > 0) {
		return &decidedRun{RunDecision: &RunDecision{Answer: agentrules.Answer{
			Decision: agentrules.DecidedYes, Reason: "Nothing holds this back.", From: []agentrules.Source{},
		}}}, nil
	}
	tool, known := agentrules.FindTool(req.Tool)
	if req.Page != "" {
		tool.Page = req.Page
	}
	if req.Page != "" || req.Rule != "" {
		tool.Rule = req.Rule
	}
	page, hasPage := agentrules.FindPage(tool.Page)
	if req.Audience == "" {
		req.Audience = reaches(tool, page)
	}
	if (!known && !hasPage) || (tool.Page != "" && !page.HasRule(tool.Rule)) || (page.Space && req.SpaceID == "") ||
		!slices.Contains([]string{agentrules.Owner, agentrules.Space, agentrules.Outside}, req.Audience) {
		return nil, ErrOwnerSyncInvalid
	}
	if req.SpaceID != "" {
		if !run.AllowsSpace(req.SpaceID) {
			return nil, ErrSpaceForbidden
		}
		if _, err := requireSpaceMemberTx(ctx, tx, req.SpaceID, run.OwnerUserID); err != nil {
			return nil, err
		}
	}
	decided := &decidedRun{tool: tool, reqPageIDs: req.Places["page"], target: req.Target, call: agentrules.Call{
		Page: tool.Page, Rule: tool.Rule, SpaceID: req.SpaceID, Audience: req.Audience,
		Never: tool.Never, Speaks: tool.Speaks, StartsMore: tool.StartsMore, OwnChat: run.isOwnChat(),
	}}
	call := &decided.call
	decision := &RunDecision{Tool: req.Tool, Page: tool.Page, Rule: tool.Rule}
	decided.RunDecision = decision
	var err error
	if page.Space {
		decided.docSpaceID, decision.SpaceID = req.SpaceID, req.SpaceID
		if decided.places, err = runPlacesTx(ctx, tx, req.SpaceID, req.Places); err != nil {
			return nil, err
		}
		call.Places = decided.places
		if call.Kept, err = keptPrivateTx(ctx, tx, tool, req); err != nil {
			return nil, err
		}
		decision.Kept = call.Kept
	} else if req.Audience == agentrules.Space && req.SpaceID != "" {
		decision.SpaceID = req.SpaceID
	}
	if tool.Page != "" {
		space, err := permitSpaceTx(ctx, tx, decided.docSpaceID)
		if err != nil {
			return nil, err
		}
		doc, err := pagePermitTx(ctx, tx, run.OwnerUserID, space, page)
		if err != nil {
			return nil, err
		}
		decision.SpaceName, decision.Version = space.name, doc.Version
		call.SpaceName, call.Rules = space.name, doc.rules
		if keeps && call.Counts() {
			if err := lockTx(ctx, tx, "run-changes:"+run.OwnerUserID+":"+decided.docSpaceID+":"+tool.Page); err != nil {
				return nil, err
			}
		}
		if call.Changes, err = countedTx(ctx, tx, `SELECT count(*) FROM owner_run_changes WHERE owner_user_id=$1 AND space_id=$2 AND page=$3
			AND created_at>now()-interval '1 hour'`, run.OwnerUserID, decided.docSpaceID, tool.Page); err != nil {
			return nil, err
		}
	}
	if call.Sources, call.OutsideText, err = runSourcesTx(ctx, tx, run); err != nil {
		return nil, err
	}
	if req.OutsideText || len(req.OutsideSources) > 0 {
		call.OutsideText = true
	}
	right := tool.Right
	if right == "" {
		right = agentrules.RightOf(tool.Page, tool.Rule)
	}
	decision.Answer = stricter(agentrules.Decide(*call), run.says(right, tool.Page, decided.docSpaceID, tool.Speaks))
	// The guard's place on the server. It comes last, and only a person's answer to this very call gets past it.
	if tool.Loses && (decision.Decision == agentrules.DecidedYes || decision.Decision == agentrules.DecidedAsk) {
		decision.Decision, decision.Reason = agentrules.DecidedAsk, "This can't be brought back, so its owner looks at it first."
	}
	if kept := decided.keptPlaces(); len(kept) == 1 {
		decision.Place = kept[0]
	} else if len(decided.places) == 1 {
		decision.Place = decided.places[0]
	}
	return decided, nil
}

// noteTx keeps what an allowed call read and changed.
func (d *decidedRun) noteTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) error {
	if d.Page == "" {
		return nil
	}
	// Remembering writes to memory rather than recalling it; reads of existing memory files are recorded when opened.
	if d.Tool != "memory.remember" {
		places := d.places
		if len(places) == 0 {
			places = []string{""}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private)
			SELECT $1,$2,$3,p.key,$5 OR (p.key<>'' AND NOT permit_open(split_part(p.key,':',1),substr(p.key,strpos(p.key,':')+1)))
			FROM unnest($4::text[]) AS p(key) ORDER BY p.key`+noteSourceSQL, run.RootRunID, d.docSpaceID, d.Page, pq.Array(places), d.tool.Private); err != nil {
			return err
		}
	}
	if !d.call.Counts() {
		return nil
	}
	return tx.QueryRowContext(ctx, `INSERT INTO owner_run_changes(owner_user_id,space_id,page) VALUES($1,$2,$3) RETURNING id`,
		run.OwnerUserID, d.docSpaceID, d.Page).Scan(&d.changeID)
}

// CheckRun answers whether a run may do something, before it does.
func (db *Database) CheckRun(ctx context.Context, run *OwnerRun, req RunRequest) (*RunDecision, error) {
	var out *RunDecision
	tool, _ := agentrules.FindTool(req.Tool)
	keeps := slices.Contains(append(onComputer, agentrules.Work), cmp.Or(req.Page, tool.Page))
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if req.OutsideText || len(req.OutsideSources) > 0 {
			if err := noteRunOutsideTx(ctx, tx, run.RootRunID, req.OutsideSources, req.OutsideText); err != nil {
				return err
			}
		}
		decided, err := decideRunTx(ctx, tx, run, req, keeps)
		if err != nil {
			return err
		}
		out = decided.RunDecision
		if (slices.Contains(onComputer, out.Page) && (out.Decision == agentrules.DecidedYes || out.Decision == agentrules.DecidedAsk)) ||
			(out.Page == agentrules.Work && out.Decision == agentrules.DecidedYes) {
			return decided.noteTx(ctx, tx, run)
		}
		return nil
	})
	return out, err
}

// RunPagePermit gives a run the permit of a page to read.
func (db *Database) RunPagePermit(ctx context.Context, run *OwnerRun, spaceID, pageID string) (*PagePermit, error) {
	page, known := agentrules.FindPage(pageID)
	if !known || page.Space != (spaceID != "") {
		return nil, ErrOwnerSyncInvalid
	}
	var out *PagePermit
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if spaceID != "" {
			if !run.AllowsSpace(spaceID) {
				return ErrSpaceForbidden
			}
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, run.OwnerUserID); err != nil {
				return err
			}
		}
		space, err := permitSpaceTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		doc, err := pagePermitTx(ctx, tx, run.OwnerUserID, space, page)
		if err != nil {
			return err
		}
		out = &doc.PagePermit
		return nil
	})
	return out, err
}
