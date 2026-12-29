package db

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"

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

// Context lets the queries behind an allowed request leave out what the documents hold back.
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
}

// placesOf find the places things are in. A page counts with the notebook around it.
var placesOf = map[string]string{
	"channel": `SELECT 'channel:'||c.id FROM space_conversations c WHERE c.space_id=$1 AND c.id=ANY($2)`,
	"message": `SELECT 'channel:'||m.conversation_id FROM space_messages m WHERE m.space_id=$1 AND m.id=ANY($2) AND m.conversation_id IS NOT NULL`,
	"team":    `SELECT 'team:'||t.id FROM space_teams t WHERE t.space_id=$1 AND t.id=ANY($2)`,
	"task":    `SELECT 'team:'||t.team_id FROM space_tasks t WHERE t.space_id=$1 AND t.id=ANY($2)`,
	"comment": `SELECT 'team:'||t.team_id FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id WHERE t.space_id=$1 AND c.id=ANY($2)`,
	"project": `SELECT 'team:'||w.team_id FROM space_project_teams w WHERE w.space_id=$1 AND w.project_id=ANY($2)`,
	"page": `SELECT 'page:'||around.id FROM space_artifacts a LEFT JOIN space_artifacts p ON p.id=a.page_id
		CROSS JOIN LATERAL unnest(ARRAY[a.id,a.page_id,a.notebook_id,p.notebook_id]) AS around(id)
		WHERE a.space_id=$1 AND a.id=ANY($2) AND around.id IS NOT NULL`,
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

// runSourcesTx is what a run's family has read, with what the documents say now about taking it elsewhere.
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

// keptPrivateTx holds for writing in the Library where nobody but the owner can open it: their private pages, and a new
// file or page, which starts private outside a shared notebook.
func keptPrivateTx(ctx context.Context, tx *sql.Tx, tool agentrules.Tool, req RunRequest) (bool, error) {
	if tool.Page != agentrules.Library || tool.Speaks || req.Shares || (tool.Rule != "edit" && tool.Rule != "create") {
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
	err := tx.QueryRowContext(ctx, `SELECT bool_and(a.id IS NOT NULL AND NOT misty_open_place('page',asked.id))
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
	decided := &decidedRun{tool: tool, reqPageIDs: req.Places["page"], call: agentrules.Call{
		Page: tool.Page, Rule: tool.Rule, SpaceID: req.SpaceID, Audience: req.Audience,
		Never: tool.Never, Speaks: tool.Speaks, StartsMore: tool.StartsMore,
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
		space, err := documentSpaceTx(ctx, tx, decided.docSpaceID)
		if err != nil {
			return nil, err
		}
		doc, err := permissionDocumentTx(ctx, tx, run.OwnerUserID, space, page)
		if err != nil {
			return nil, err
		}
		decision.SpaceName, decision.Version = space.name, doc.Version
		call.SpaceName, call.Rules = space.name, doc.rules
		if call.Read, err = runReadDocumentTx(ctx, tx, run.ID, doc.PermissionDocument); err != nil {
			return nil, err
		}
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
	decision.Answer = agentrules.Decide(*call)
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
			SELECT $1,$2,$3,p.key,$5 OR (p.key<>'' AND NOT misty_open_place(split_part(p.key,':',1),substr(p.key,strpos(p.key,':')+1)))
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
	// The app does these by itself, so this is all the server ever hears of them.
	local := []string{agentrules.MyWork, agentrules.Hub, agentrules.Settings}
	tool, _ := agentrules.FindTool(req.Tool)
	keeps := slices.Contains(append(local, agentrules.Work), cmp.Or(req.Page, tool.Page))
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
		if (slices.Contains(local, out.Page) && (out.Decision == agentrules.DecidedYes || out.Decision == agentrules.DecidedAsk)) ||
			(out.Page == agentrules.Work && out.Decision == agentrules.DecidedYes) {
			return decided.noteTx(ctx, tx, run)
		}
		return nil
	})
	return out, err
}

// AllowRun decides a request that is about to happen. When it may, what it reads and changes is kept, and a yes for
// once is used up. ForgiveRun gives both back if nothing came of it. A family that used up its minutes or money may
// do nothing more.
func (db *Database) AllowRun(ctx context.Context, run *OwnerRun, req RunRequest) (*RunDecision, error) {
	var out *RunDecision
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireRunRoomTx(ctx, tx, run.RootRunID); err != nil {
			return err
		}
		if req.OutsideText || len(req.OutsideSources) > 0 {
			if err := noteRunOutsideTx(ctx, tx, run.RootRunID, req.OutsideSources, req.OutsideText); err != nil {
				return err
			}
		}
		decided, err := decideRunTx(ctx, tx, run, req, true)
		if err != nil {
			return err
		}
		out = decided.RunDecision
		shown := []string{}
		if out.Decision == agentrules.DecidedAsk && req.Approval != "" {
			approve := decided.approvedTx
			if req.Staging {
				approve = decided.coveredTx
			}
			approved, err := approve(ctx, tx, run, req.Approval)
			if err != nil {
				return err
			}
			if approved {
				out.Decision, shown = agentrules.DecidedYes, decided.places
			}
		}
		if out.Decision != agentrules.DecidedYes {
			return nil
		}
		spaceIDs := []string{req.SpaceID}
		if req.SpaceID == "" {
			if spaceIDs, err = runSpacesTx(ctx, tx, run); err != nil {
				return err
			}
		}
		hidden, err := hiddenPlacesTx(ctx, tx, run.OwnerUserID, spaceIDs, out.Page, out.Rule, shown)
		if err != nil {
			return err
		}
		out.access = &RunAccess{run: run, hidden: hidden, approval: req.Approval}
		if req.Staging {
			return nil
		}
		return decided.noteTx(ctx, tx, run)
	})
	return out, err
}

func (d *decidedRun) keptPlaces() []string {
	kept := []string{}
	for _, rules := range d.call.Rules {
		for _, key := range rules.Kept(d.Rule) {
			if slices.Contains(d.places, key) && !slices.Contains(kept, key) {
				kept = append(kept, key)
			}
		}
	}
	slices.Sort(kept)
	return kept
}

func (d *decidedRun) placeApproved(questionPlace string) bool {
	kept := d.keptPlaces()
	if questionPlace == "" {
		return len(kept) == 0
	}
	if !slices.Contains(d.places, questionPlace) {
		return false
	}
	singlePage := len(d.reqPageIDs) == 1 && questionPlace == "page:"+d.reqPageIDs[0]
	for _, key := range kept {
		if key != questionPlace && (!singlePage || !strings.HasPrefix(key, "page:")) {
			return false
		}
	}
	return true
}

// allowPublicMemoryWriteTx enforces Space-audience sharing rules when a run updates an already-public How-to.
func allowPublicMemoryWriteTx(ctx context.Context, tx *sql.Tx, access *RunAccess, spaceID string) error {
	decided, err := decideRunTx(ctx, tx, access.run, RunRequest{
		Tool: "memory.remember", SpaceID: spaceID, Audience: agentrules.Space, Approval: access.approval,
	}, true)
	if err != nil {
		return err
	}
	if decided.Decision == agentrules.DecidedAsk && access.approval != "" {
		approved, err := decided.approvedTx(ctx, tx, access.run, access.approval)
		if err != nil {
			return err
		}
		if approved {
			decided.Decision = agentrules.DecidedYes
		}
	}
	if decided.Decision != agentrules.DecidedYes {
		return &RunDecisionError{Decision: decided.RunDecision}
	}
	return nil
}

// RunDocument gives a run the document of a page to read, and remembers that it did.
func (db *Database) RunDocument(ctx context.Context, run *OwnerRun, spaceID, pageID string) (*PermissionDocument, error) {
	page, known := agentrules.FindPage(pageID)
	if !known || page.Space != (spaceID != "") {
		return nil, ErrOwnerSyncInvalid
	}
	var out *PermissionDocument
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if spaceID != "" {
			if !run.AllowsSpace(spaceID) {
				return ErrSpaceForbidden
			}
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, run.OwnerUserID); err != nil {
				return err
			}
		}
		space, err := documentSpaceTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		doc, err := permissionDocumentTx(ctx, tx, run.OwnerUserID, space, page)
		if err != nil {
			return err
		}
		out = &doc.PermissionDocument
		_, err = tx.ExecContext(ctx, `INSERT INTO owner_run_documents(run_id,space_id,page,version) VALUES($1,$2,$3,$4)
			ON CONFLICT(run_id,space_id,page) DO UPDATE SET version=EXCLUDED.version,read_at=now()`, run.ID, spaceID, page.ID, doc.Version)
		return err
	})
	return out, err
}
