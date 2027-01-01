package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
)

// Permit is what the owner and their Spaces let agents do, all at once. A run gets it when it starts and carries it
// along, so a tool looks there instead of asking. It opens nothing on this server: every request a run makes about a
// Space is still decided when it comes.
type Permit struct {
	// Given is what the run, those above it and the Bots' cards allow together.
	Given permit.Given `json:"given"`
	// Own are the owner's rules for every page, with the signature their computer checks.
	Own []PermitRules `json:"own"`
	// Spaces are the ones the run may work in.
	Spaces []PermitSpace `json:"spaces"`
}

type PermitRules struct {
	Page             string          `json:"page"`
	Revision         int64           `json:"revision"`
	Rules            json.RawMessage `json:"rules"`
	Signature        string          `json:"signature,omitempty"`
	SignedByDeviceID string          `json:"signed_by_device_id,omitempty"`
}

type PermitSpace struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Pages []PermitRules `json:"pages"`
}

// permitTx puts a run's permit together. A page whose rules were never changed has Misty's own at revision 0.
func permitTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) (*Permit, error) {
	permit := &Permit{Given: run.permit.Given(), Own: []PermitRules{}, Spaces: []PermitSpace{}}
	signed, err := idsTx(ctx, tx, `SELECT page FROM permit_rules WHERE owner_user_id=$1 AND signature<>''`, run.OwnerUserID)
	if err != nil {
		return nil, err
	}
	for _, page := range agentrules.Pages() {
		own := savedRules{Rules: page.Defaults(true)}
		if slices.Contains(signed, page.ID) {
			own, err = ownRulesTx(ctx, tx, run.OwnerUserID, page)
		} else {
			own.raw, err = json.Marshal(own.Rules)
		}
		if err != nil {
			return nil, err
		}
		permit.Own = append(permit.Own, PermitRules{Page: page.ID, Revision: own.revision, Rules: own.raw,
			Signature: own.signature, SignedByDeviceID: own.signedBy})
	}
	spaceIDs, err := runSpacesTx(ctx, tx, run)
	if err != nil || len(spaceIDs) == 0 {
		return permit, err
	}
	saved := map[string]PermitRules{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var spaceID string
		var raw []byte
		var rules PermitRules
		if err := rows.Scan(&spaceID, &rules.Page, &rules.Revision, &raw); err != nil {
			return err
		}
		rules.Rules = raw
		saved[spaceID+" "+rules.Page] = rules
		return nil
	}, `SELECT space_id,page,revision,rules FROM permit_rules WHERE space_id=ANY($1) AND page<>'' AND rules IS NOT NULL`, pq.Array(spaceIDs)); err != nil {
		return nil, err
	}
	err = eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		space := PermitSpace{Pages: []PermitRules{}}
		if err := rows.Scan(&space.ID, &space.Name); err != nil {
			return err
		}
		for _, page := range agentrules.Pages() {
			if !page.Space {
				continue
			}
			rules, changed := saved[space.ID+" "+page.ID]
			if !changed {
				raw, err := json.Marshal(page.Defaults(false))
				if err != nil {
					return err
				}
				rules = PermitRules{Page: page.ID, Rules: raw}
			}
			space.Pages = append(space.Pages, rules)
		}
		permit.Spaces = append(permit.Spaces, space)
		return nil
	}, `SELECT id,name FROM spaces WHERE id=ANY($1) ORDER BY id`, pq.Array(spaceIDs))
	return permit, err
}

// RunPermit gives a run its permit again, after the rules changed while it was going.
func (db *Database) RunPermit(ctx context.Context, run *OwnerRun) (*Permit, error) {
	var out *Permit
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = permitTx(ctx, tx, run)
		return err
	})
	return out, err
}

// RunReads is what a run used without this server: the owner's own pages on their computer, and the web. It comes along
// with the run's next request, because what may leave depends on it.
type RunReads struct {
	// Pages are the owner's own, each with whether something private was read there.
	Pages       map[string]bool `json:"pages"`
	Outside     []string        `json:"outside"`
	OutsideText bool            `json:"outside_text"`
}

// NoteRunReads keeps what a run says it read, before anything about its request is decided.
func (db *Database) NoteRunReads(ctx context.Context, run *OwnerRun, reads RunReads) error {
	pages, private := slices.Sorted(maps.Keys(reads.Pages)), []bool{}
	for _, id := range pages {
		if page, known := agentrules.FindPage(id); !known || page.Space {
			return ErrOwnerSyncInvalid
		}
		private = append(private, reads.Pages[id])
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := noteRunOutsideTx(ctx, tx, run.RootRunID, reads.Outside, reads.OutsideText); err != nil || len(pages) == 0 {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private)
			SELECT $1,'',p.id,'',p.private FROM unnest($2::text[],$3::bool[]) AS p(id,private) ORDER BY p.id`+noteSourceSQL,
			run.RootRunID, pq.Array(pages), pq.Array(private))
		return err
	})
}
