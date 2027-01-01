package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/permit"
)

const (
	// AccountTopicRuns says that one of the owner's runs started, ended or was stopped. Its ID is the run's.
	AccountTopicRuns = "runs"

	maxRunDepth  = 2
	maxRunLimit  = 1000000
	maxRunsShown = 100
	// Every run that is going on is shown, up to more than anyone's computers work on at once.
	maxActiveRunsShown = 500
	// A computer renews a run's pass while it works, so one whose passes ran out this long ago is gone.
	lostRunAfter = 15 * time.Minute
	runsKept     = 30 * 24 * time.Hour
	// How many finished families one pass of the tidy job lets go.
	oldFamiliesAtOnce = 200
)

var (
	ErrRunTooDeep = errors.New("agents start each other two levels deep at most")
	ErrRunStopped = errors.New("the run was stopped")
	ErrRunLimit   = errors.New("the run has used up its limit")
)

// OwnerRun is one agent turn or Bot job. Runs that one started share its limits, its Stop and what they have read, by
// having the same root.
type OwnerRun struct {
	ID string `json:"id"`
	// Given is what this run was started with, narrowed to what the run around it has.
	Given       permit.Given `json:"given"`
	OwnerUserID string       `json:"-"`
	DeviceID    string       `json:"device_id"`
	Kind        string       `json:"kind"`
	BotID       string       `json:"bot_id,omitempty"`
	JobID       string       `json:"job_id,omitempty"`
	SessionID   string       `json:"session_id"`
	ParentRunID string       `json:"parent_run_id,omitempty"`
	RootRunID   string       `json:"root_run_id"`
	Depth       int          `json:"depth"`
	Title       string       `json:"title"`
	State       string       `json:"state"`
	SecondsUsed int          `json:"seconds_used"`
	CentsUsed   int          `json:"cents_used"`
	StartedAt   time.Time    `json:"started_at"`
	FinishedAt  *time.Time   `json:"finished_at,omitempty"`
	// Stopped holds once someone stopped its family. A run that had already ended keeps its State.
	Stopped bool `json:"stopped"`
	// OverLimit is only filled in when a run says what it used: it, or a run above it, has used up its limit.
	OverLimit bool `json:"over_limit,omitempty"`

	// SpaceIDs are the Spaces that the run, those above it and their Bots' cards allow together. Nil is every one the owner
	// is in, and empty is none.
	SpaceIDs []string `json:"-"`

	firstRunID string
	lost       bool
	permit     permit.Permit
	cards      []permit.Rule
}

func (r *OwnerRun) AllowsSpace(spaceID string) bool {
	return r.SpaceIDs == nil || slices.Contains(r.SpaceIDs, spaceID)
}

// firstRunSQL names the job a run belongs to by the job's first run, which has no other. sameJobSQL are the runs of one
// owner's job that a run is part of.
const (
	firstRunSQL = `COALESCE(NULLIF(first_run_id,''),id)`
	sameJobSQL  = `(root_run_id,` + firstRunSQL + `)=(SELECT root_run_id,` + firstRunSQL + ` FROM owner_runs WHERE id=$1 AND owner_user_id=$2)`
)

const ownerRunColumns = `id,owner_user_id,device_id,kind,bot_id,job_id,session_id,parent_run_id,root_run_id,depth,title,state,
	given,seconds_used,cents_used,started_at,finished_at,stopped_at IS NOT NULL,` + firstRunSQL + `,lost_at IS NOT NULL`

func scanOwnerRun(row interface{ Scan(...any) error }) (*OwnerRun, error) {
	var run OwnerRun
	var given []byte
	err := row.Scan(&run.ID, &run.OwnerUserID, &run.DeviceID, &run.Kind, &run.BotID, &run.JobID, &run.SessionID, &run.ParentRunID,
		&run.RootRunID, &run.Depth, &run.Title, &run.State, &given, &run.SecondsUsed, &run.CentsUsed,
		&run.StartedAt, &run.FinishedAt, &run.Stopped, &run.firstRunID, &run.lost)
	if err != nil {
		return nil, err
	}
	// What can't be read any more allows nothing.
	run.Given, _ = permit.ReadGiven(given)
	run.reaches(run.Given.Reach[permit.Space])
	return &run, nil
}

func (r *OwnerRun) reaches(spaces permit.Only) {
	r.SpaceIDs = nil
	if !spaces.Any {
		r.SpaceIDs = append([]string{}, spaces.These...)
	}
}

func ownerRunTx(ctx context.Context, tx *sql.Tx, userID, runID string) (*OwnerRun, error) {
	run, err := scanOwnerRun(tx.QueryRowContext(ctx, `SELECT `+ownerRunColumns+` FROM owner_runs WHERE id=$1 AND owner_user_id=$2`, runID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	return run, err
}

type StartRunInput struct {
	ID          string
	Kind        string
	BotID       string
	JobID       string
	SessionID   string
	Title       string
	ParentRunID string
	DeviceID    string
	// Given is what its computer wants the run to have.
	Given permit.Given
	// ContinuesRunID is the earlier run whose job this one goes on with.
	ContinuesRunID string
	// ExchangeID is what another Bot asked for, when that is where the job came from.
	ExchangeID string
}

type StartedRun struct {
	Run  *OwnerRun `json:"run"`
	Pass RunPass   `json:"pass"`
	// Permit comes with a run that starts. A renewed pass leaves it out.
	Permit *Permit `json:"permit,omitempty"`
}

// StartRun registers what an agent or Bot is about to do and hands its computer the pass for it. Asking again for a run
// that is still going gives a new pass.
func (db *Database) StartRun(ctx context.Context, userID string, in StartRunInput) (*StartedRun, error) {
	for _, id := range []*string{&in.ID, &in.BotID, &in.JobID, &in.SessionID, &in.ParentRunID, &in.DeviceID, &in.ContinuesRunID,
		&in.ExchangeID} {
		if *id = strings.TrimSpace(*id); len(*id) > 128 {
			return nil, ErrOwnerSyncInvalid
		}
	}
	if in.ID == "" || in.DeviceID == "" || !in.Given.Valid() {
		return nil, ErrOwnerSyncInvalid
	}
	switch in.Kind {
	case "agent":
		if in.ExchangeID != "" {
			return nil, ErrOwnerSyncInvalid
		}
		in.BotID, in.JobID = "", ""
	case "bot":
		if in.JobID = cmp.Or(in.JobID, in.ID); in.JobID != in.ID || in.BotID == "" {
			return nil, ErrOwnerSyncInvalid
		}
	default:
		return nil, ErrOwnerSyncInvalid
	}
	var out *StartedRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same lock as a stop, so nothing starts in a family while it is being stopped.
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		if err := requireConfirmedDeviceTx(ctx, tx, userID, in.DeviceID); err != nil {
			return err
		}
		run, err := startRunTx(ctx, tx, userID, in)
		if err != nil {
			return err
		}
		pass, err := issueRunPassTx(ctx, tx, run, runPassTTL)
		if err != nil {
			return err
		}
		if err := run.holdTx(ctx, tx); err != nil {
			return err
		}
		permit, err := permitTx(ctx, tx, run)
		out = &StartedRun{Run: run, Pass: pass, Permit: permit}
		return cmp.Or(err, tellRunTx(ctx, tx, userID, run.ID))
	})
	return out, err
}

// requireRunRoomTx refuses more work once a run, or one above it, has used up its limit. Everything it started counts, and
// so do the other runs of the same job.
func requireRunRoomTx(ctx context.Context, tx *sql.Tx, runID string) error {
	var over bool
	if err := tx.QueryRowContext(ctx, `WITH held AS (SELECT id,root_run_id,`+firstRunSQL+` AS first,COALESCE((given->>'minutes')::int,0) AS minutes,
			COALESCE((given->>'cents')::int,0) AS cents FROM owner_runs
			WHERE id IN (SELECT unnest(ARRAY[id,parent_run_id,root_run_id]) FROM owner_runs WHERE id=$1))
		SELECT COALESCE(bool_or((held.minutes>0 AND used.seconds>=held.minutes*60) OR (held.cents>0 AND used.cents>=held.cents)),false)
		FROM held, LATERAL (SELECT sum(GREATEST(r.seconds_used,COALESCE(j.working_seconds,0))) AS seconds,
				sum(GREATEST(r.cents_used,COALESCE(j.cost_cents,0))) AS cents
			FROM owner_runs r LEFT JOIN owner_bot_jobs j ON j.id=r.job_id WHERE r.root_run_id=held.root_run_id
				AND (held.first=held.root_run_id OR COALESCE(NULLIF(r.first_run_id,''),r.id)=held.first OR r.parent_run_id IN
					(SELECT id FROM owner_runs WHERE root_run_id=held.root_run_id AND `+firstRunSQL+`=held.first))) used
		WHERE held.minutes>0 OR held.cents>0`, runID).Scan(&over); err != nil {
		return err
	}
	if over {
		return ErrRunLimit
	}
	return nil
}

type RunPatch struct {
	State       string
	SecondsUsed *int
	CentsUsed   *int
}

// UpdateRun keeps what a run has used, and ends it. Only its own computer can.
func (db *Database) UpdateRun(ctx context.Context, userID, runID, deviceID string, patch RunPatch) (*OwnerRun, error) {
	if patch.State != "" && patch.State != "done" && patch.State != "failed" && patch.State != "running" {
		return nil, ErrOwnerSyncInvalid
	}
	for _, used := range []*int{patch.SecondsUsed, patch.CentsUsed} {
		if used != nil && (*used < 0 || *used > maxRunLimit*60) {
			return nil, ErrOwnerSyncInvalid
		}
	}
	var out *OwnerRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		run, err := ownerRunTx(ctx, tx, userID, runID)
		if err != nil {
			return err
		}
		if run.DeviceID != deviceID {
			return ErrOwnerSyncForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_runs SET seconds_used=GREATEST(seconds_used,COALESCE($2,0)),cents_used=GREATEST(cents_used,COALESCE($3,0))
			WHERE id=$1`, runID, patch.SecondsUsed, patch.CentsUsed); err != nil {
			return err
		}
		if patch.State == "done" || patch.State == "failed" {
			if err := endRunsTx(ctx, tx, []string{runID}, patch.State); err != nil {
				return err
			}
		}
		if out, err = ownerRunTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		err = requireRunRoomTx(ctx, tx, run.ID)
		if out.OverLimit = errors.Is(err, ErrRunLimit); out.OverLimit {
			return nil
		}
		return err
	})
	if err == nil && out.Stopped {
		return nil, ErrRunStopped
	}
	return out, err
}

// OwnerRun finds one of someone's runs.
func (db *Database) OwnerRun(ctx context.Context, userID, runID string) (*OwnerRun, error) {
	var out *OwnerRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = ownerRunTx(ctx, tx, userID, strings.TrimSpace(runID))
		return err
	})
	return out, err
}

// OwnerRuns lists someone's newest runs, or all that are going on now.
func (db *Database) OwnerRuns(ctx context.Context, userID string, active bool) ([]OwnerRun, error) {
	runs := []OwnerRun{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			run, err := scanOwnerRun(rows)
			if err == nil {
				runs = append(runs, *run)
			}
			return err
		}, `SELECT `+ownerRunColumns+` FROM owner_runs WHERE owner_user_id=$1 AND (state='running' OR NOT $2)
			ORDER BY started_at DESC,id LIMIT CASE WHEN $2 THEN $4::bigint ELSE $3::bigint END`, userID, active, maxRunsShown, maxActiveRunsShown)
	})
	return runs, err
}
