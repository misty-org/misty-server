package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/misty-org/misty-server/internal/agentrules"
)

// carriedSource is something a run had read when it wrote an automation, as owner_run_sources keeps it.
type carriedSource struct {
	SpaceID string `json:"space_id"`
	Name    string `json:"name"`
	Page    string `json:"page"`
	Place   string `json:"place"`
	Private bool   `json:"private"`
	Kind    string `json:"source_kind"`
}

// AutomationCarried is what an automation's owner is told about where its words came from.
type AutomationCarried struct {
	Private bool     `json:"private"`
	Outside bool     `json:"outside"`
	Labels  []string `json:"labels"`
}

func carriedSummary(sources []carriedSource) AutomationCarried {
	out := AutomationCarried{Labels: []string{}}
	for _, source := range sources {
		out.Private = out.Private || source.Private
		// Other people write in a Space too.
		out.Outside = out.Outside || source.Kind != "" || source.SpaceID != ""
		label := source.Place
		if source.Kind == "" {
			page, _ := agentrules.FindPage(source.Page)
			title := cmp.Or(page.Title, source.Page)
			if label = "your " + title; source.SpaceID != "" {
				label = agentrules.PageIn(source.Page, source.Name)
			}
		}
		if label != "" && !slices.Contains(out.Labels, label) {
			out.Labels = append(out.Labels, label)
		}
	}
	return out
}

func carriedJSON(sources []carriedSource) string {
	if len(sources) == 0 {
		return "[]"
	}
	raw, _ := json.Marshal(sources)
	return string(raw)
}

// carriedByRunTx adds what the asking run's family has read to what an automation carries already. A person carries
// nothing.
func carriedByRunTx(ctx context.Context, tx *sql.Tx, already []carriedSource) ([]carriedSource, error) {
	access := runAccessFrom(ctx)
	if access == nil {
		return already, nil
	}
	carried := slices.Clone(already)
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var read carriedSource
		if err := rows.Scan(&read.SpaceID, &read.Name, &read.Page, &read.Place, &read.Private, &read.Kind); err != nil {
			return err
		}
		at := slices.IndexFunc(carried, func(known carriedSource) bool {
			return known.SpaceID == read.SpaceID && known.Page == read.Page && known.Place == read.Place
		})
		if at < 0 {
			carried = append(carried, read)
			return nil
		}
		carried[at].Private = carried[at].Private || read.Private
		return nil
	}, `SELECT r.space_id,COALESCE(s.name,''),r.page,r.place,r.private,r.source_kind FROM owner_run_sources r LEFT JOIN spaces s ON s.id=r.space_id
		WHERE r.root_run_id=$1 ORDER BY r.space_id,r.page,r.place`, access.run.RootRunID)
	return carried, err
}

// carryIntoRunTx gives the run that does an automation what the automation carries, so that its words don't lose where
// they came from. The automation's run is named, or it is the one its computer is starting now.
func carryIntoRunTx(ctx context.Context, tx *sql.Tx, run *OwnerRun, automationRunID string) error {
	doing, err := idsTx(ctx, tx, `SELECT r.id FROM owner_bot_automation_runs r JOIN owner_bot_jobs j ON j.id=$4
		WHERE r.owner_user_id=$1 AND r.bot_id=$2 AND r.device_id=$3 AND r.state='running'
			AND (r.id=$5 OR ($5='' AND r.job_id='' AND j.origin_kind='automation'))`, run.OwnerUserID, run.BotID, run.DeviceID, run.JobID, automationRunID)
	if err != nil {
		return err
	}
	if len(doing) == 0 {
		if automationRunID != "" {
			return ErrOwnerSyncNotFound
		}
		return nil
	}
	if automationRunID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automation_runs SET job_id=$2 WHERE id=$1`, automationRunID, run.JobID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place,private,source_kind)
		SELECT $1,c.space_id,c.page,c.place,bool_or(c.private),max(c.source_kind)
		FROM owner_bot_automation_runs r JOIN owner_bot_automations a ON a.id=r.automation_id,
			jsonb_to_recordset(a.carried) AS c(space_id text,page text,place text,private boolean,source_kind text)
		WHERE r.id=ANY($2) GROUP BY c.space_id,c.page,c.place`+noteSourceSQL, run.RootRunID, textArray(doing))
	return err
}
