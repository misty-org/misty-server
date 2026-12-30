package db

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/misty-org/misty-server/internal/agentrules"
)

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
