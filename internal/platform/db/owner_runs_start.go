package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// cleanSpaceIDs keeps the difference between nil, which is every Space, and an empty list, which is none.
func cleanSpaceIDs(spaceIDs []string) []string {
	if spaceIDs == nil {
		return nil
	}
	return cleanStringList(spaceIDs, 128)
}

// sharedSpaces are the Spaces in both lists, where nil is every Space.
func sharedSpaces(a, b []string) []string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return slices.DeleteFunc(slices.Clone(a), func(id string) bool { return !slices.Contains(b, id) })
}

// startRunTx is the one way a run comes to be. Its caller holds the owner's runs lock.
func startRunTx(ctx context.Context, tx *sql.Tx, userID string, in StartRunInput) (*OwnerRun, error) {
	known, err := scanOwnerRun(tx.QueryRowContext(ctx, `SELECT `+ownerRunColumns+` FROM owner_runs WHERE id=$1`, in.ID))
	if err == nil {
		if known.OwnerUserID != userID || known.DeviceID != in.DeviceID || known.Kind != in.Kind || known.BotID != in.BotID {
			return nil, ErrOwnerSyncConflict
		}
		if known.State != "running" && !known.Stopped && !known.lost {
			return nil, ErrOwnerSyncConflict
		}
		return keepRunGoingTx(ctx, tx, known)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	spaceIDs := cleanSpaceIDs(in.SpaceIDs)
	if in.Kind == "bot" {
		allowed, err := botRunSpacesTx(ctx, tx, userID, in)
		if err != nil {
			return nil, err
		}
		spaceIDs = sharedSpaces(spaceIDs, allowed)
		if err := findAskerTx(ctx, tx, userID, &in); err != nil {
			return nil, err
		}
	}
	place, err := runPlaceTx(ctx, tx, userID, in)
	if err != nil {
		return nil, err
	}
	run, err := scanOwnerRun(tx.QueryRowContext(ctx, `INSERT INTO owner_runs(id,owner_user_id,device_id,kind,bot_id,job_id,session_id,parent_run_id,
			root_run_id,first_run_id,depth,title,space_ids,minutes_limit,cents_limit)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING `+ownerRunColumns,
		in.ID, userID, in.DeviceID, in.Kind, in.BotID, in.JobID, in.SessionID, place.parentID, place.rootID, place.firstID, place.depth,
		clipText(in.Title, 200), textArray(sharedSpaces(spaceIDs, place.spaceIDs)), place.minutesLimit, place.centsLimit))
	if err != nil {
		return nil, err
	}
	if in.ExchangeID != "" {
		if err := startExchangeTx(ctx, tx, userID, in.ExchangeID, run.JobID); err != nil {
			return nil, err
		}
	}
	if in.Kind == "bot" {
		return run, carryIntoRunTx(ctx, tx, run, in.AutomationRunID)
	}
	return run, nil
}

// runPlace is where a new run belongs: beside the runs it shares limits, Stop and sources with.
type runPlace struct {
	rootID, parentID, firstID string
	depth                     int
	spaceIDs                  []string
	minutesLimit, centsLimit  int
}

func runPlaceTx(ctx context.Context, tx *sql.Tx, userID string, in StartRunInput) (runPlace, error) {
	if in.ContinuesRunID == "" && in.ParentRunID == "" {
		return runPlace{rootID: in.ID, firstID: in.ID, minutesLimit: in.MinutesLimit, centsLimit: in.CentsLimit}, nil
	}
	around, err := ownerRunTx(ctx, tx, userID, cmp.Or(in.ContinuesRunID, in.ParentRunID))
	if err != nil {
		return runPlace{}, err
	}
	place := runPlace{rootID: around.RootRunID, parentID: around.ID, firstID: in.ID, depth: around.Depth + 1, spaceIDs: around.SpaceIDs,
		minutesLimit: around.MinutesLimit, centsLimit: around.CentsLimit}
	if in.ContinuesRunID != "" {
		if around.Kind != in.Kind || around.BotID != in.BotID {
			return runPlace{}, ErrOwnerSyncForbidden
		}
		place.parentID, place.firstID, place.depth = around.ParentRunID, around.firstRunID, around.Depth
		if in.ExchangeID != "" {
			asker, err := ownerRunTx(ctx, tx, userID, in.ParentRunID)
			if err != nil {
				return runPlace{}, err
			}
			if asker.RootRunID != around.RootRunID {
				return runPlace{}, ErrOwnerSyncConflict
			}
		}
	}
	if around.Stopped {
		return runPlace{}, ErrRunStopped
	}
	if place.depth > maxRunDepth {
		return runPlace{}, ErrRunTooDeep
	}
	return place, requireRunRoomTx(ctx, tx, place.rootID)
}

// findAskerTx puts a job that came from somewhere else under the run that asked for it. The exchange says who that was,
// also when the job's computer left it out, so that no job gets away from its family's limits, Stop and sources.
func findAskerTx(ctx context.Context, tx *sql.Tx, userID string, in *StartRunInput) error {
	var queueID, parentJobID string
	if err := tx.QueryRowContext(ctx, `SELECT queue_entry_id,parent_job_id FROM owner_bot_jobs WHERE id=$1`, in.JobID).Scan(&queueID, &parentJobID); err != nil {
		return err
	}
	behind, err := exchangeOfJobTx(ctx, tx, userID, in.JobID, queueID)
	if err != nil {
		return err
	}
	if in.ExchangeID == "" {
		in.ExchangeID = behind
	} else if behind != "" && behind != in.ExchangeID {
		return ErrOwnerSyncConflict
	}
	if in.ExchangeID == "" {
		if in.ContinuesRunID == "" {
			in.ParentRunID = cmp.Or(in.ParentRunID, parentJobID)
		}
		return nil
	}
	exchange, err := exchangeTx(ctx, tx, userID, in.ExchangeID)
	if err != nil {
		return err
	}
	if exchange.ToBotID != in.BotID {
		return ErrOwnerSyncForbidden
	}
	if exchange.ToJobID != "" && exchange.ToJobID != in.JobID {
		return ErrOwnerSyncConflict
	}
	asker, err := ownerRunTx(ctx, tx, userID, exchange.FromJobID)
	if err != nil {
		return err
	}
	if asker.Stopped {
		return ErrRunStopped
	}
	if (exchange.State != "queued" && exchange.State != "running") || !exchange.ExpiresAt.After(time.Now()) {
		return ErrExchangeNotOpen
	}
	in.ParentRunID = asker.ID
	return nil
}

// botRunSpacesTx checks that a Bot's job is really going on here, and answers the Spaces on its card. Nil is every one.
func botRunSpacesTx(ctx context.Context, tx *sql.Tx, userID string, in StartRunInput) ([]string, error) {
	if _, err := botCanRunTx(ctx, tx, userID, in.BotID, in.DeviceID); err != nil {
		return nil, err
	}
	var state, botID, deviceID string
	var card []byte
	err := tx.QueryRowContext(ctx, `SELECT j.state,j.bot_id,j.device_id,b.card_json FROM owner_bot_jobs j JOIN owner_bots b ON b.id=j.bot_id
		WHERE j.id=$1 AND j.owner_user_id=$2`, in.JobID, userID).Scan(&state, &botID, &deviceID, &card)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	if err != nil {
		return nil, err
	}
	if botID != in.BotID || deviceID != in.DeviceID {
		return nil, ErrOwnerSyncForbidden
	}
	if state != "queued" && state != "running" && state != "waiting" {
		return nil, ErrBotJobNotActive
	}
	var said struct {
		AllowedSpaces []string `json:"allowed_spaces"`
	}
	if err := json.Unmarshal(card, &said); err != nil {
		return nil, err
	}
	if len(said.AllowedSpaces) == 0 {
		return nil, nil
	}
	added, err := addedSpacesTx(ctx, tx, userID, cmp.Or(in.ContinuesRunID, in.ID))
	return append(said.AllowedSpaces, added...), err
}

// addedSpacesTx are the Spaces the owner let one job work in besides those on its Bot's card, with their fingerprint.
func addedSpacesTx(ctx context.Context, tx *sql.Tx, userID, runID string) ([]string, error) {
	return idsTx(ctx, tx, `SELECT DISTINCT m.space_id FROM owner_bot_questions q
		JOIN space_members m ON m.user_id=$2 AND jsonb_exists(q.details_json#>'{add,spaces}',m.space_id)
		WHERE q.owner_user_id=$2 AND q.state IN ('allowed_run','allowed_always') AND q.answer_signature<>''
			AND q.run_id IN (SELECT id FROM owner_runs WHERE `+sameJobSQL+`)`, runID, userID)
}
