package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
)

// coveredTx holds when the owner said yes to this with their own key: the same page, rule, Space and place, for a run
// of the same family, knowing about everything it would carry elsewhere. For agents other than Bots a yes can also be
// for the whole chat or for always. The computer that asked keeps those, and stops naming one the owner took back.
func (d *decidedRun) coveredTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, questionID string) (bool, error) {
	return d.coversTx(ctx, tx, run, questionID, false)
}

// stagedTx is coveredTx for bytes on their way. They are in no place yet, so the yes may name one: the request that
// makes something of them is held to it.
func (d *decidedRun) stagedTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, questionID string) (bool, error) {
	return d.coversTx(ctx, tx, run, questionID, len(d.places) == 0)
}

func (d *decidedRun) coversTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, questionID string, nowhere bool) (bool, error) {
	var action, place string
	var raw []byte
	var named pq.StringArray
	err := tx.QueryRowContext(ctx, `SELECT action,place,sources,ARRAY(SELECT value FROM jsonb_each_text(details_json)) FROM owner_bot_questions WHERE id=$1 AND owner_user_id=$2 AND kind='approval'
		AND page=$3 AND rule=$4 AND space_id=$5 AND used_at IS NULL AND answer_signature<>'' AND state IN ('allowed_once','allowed_run','allowed_always')
		AND (run_id IN (SELECT id FROM owner_runs WHERE root_run_id=$6)
			OR bot_id='' AND $7 AND (state='allowed_always' OR state='allowed_run' AND session_id<>'' AND session_id=$8)) FOR UPDATE`,
		strings.TrimSpace(questionID), run.OwnerUserID, d.Page, d.Rule, d.SpaceID, run.RootRunID, run.BotID == "", run.SessionID).Scan(&action, &place, &raw, &named)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	known := []agentrules.Source{}
	if err := json.Unmarshal(raw, &known); err != nil {
		return false, err
	}
	if !agentrules.Covers(known, d.From) || !nowhere && !d.placeApproved(place) || (d.tool.Speaks || d.tool.Loses) && action != d.Tool {
		return false, nil
	}
	if d.tool.Loses && slices.ContainsFunc(d.target, func(id string) bool { return !slices.Contains(named, id) }) {
		return false, nil
	}
	return true, nil
}

// approvedTx is coveredTx for the change itself, which uses up a yes for once. What can't be brought back uses up any.
func (d *decidedRun) approvedTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, questionID string) (bool, error) {
	covered, err := d.coveredTx(ctx, tx, run, questionID)
	if err != nil || !covered {
		return false, err
	}
	used, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET used_at=now() WHERE id=$1 AND (state='allowed_once' OR $2)`,
		strings.TrimSpace(questionID), d.tool.Loses)
	if err != nil {
		return false, err
	}
	if once, err := used.RowsAffected(); err != nil {
		return false, err
	} else if once > 0 {
		d.questionID = strings.TrimSpace(questionID)
	}
	return true, nil
}

// ForgiveRun gives back what an allowed request used up when it failed.
func (db *Database) ForgiveRun(ctx context.Context, decision *RunDecision) error {
	if decision.changeID == 0 && decision.questionID == "" {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM owner_run_changes WHERE id=$1`, decision.changeID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET used_at=NULL WHERE id=$1`, decision.questionID)
		return err
	})
}
