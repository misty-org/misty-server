package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const maxMemoryChanges = 60

// MemoryChange is one thing a refresh learned. Kind is learn, confirm or offer.
type MemoryChange struct {
	Kind       string          `json:"kind"`
	FactID     string          `json:"fact_id"`
	Statement  string          `json:"statement"`
	About      []MemorySubject `json:"about"`
	Sources    []MemorySource  `json:"sources"`
	ReplacesID string          `json:"replaces_id"`
	Title      string          `json:"title"`
	Content    string          `json:"content"`
	Reason     string          `json:"reason"`
}

type MemoryChanges struct {
	DeviceID string         `json:"device_id"`
	SpaceID  string         `json:"space_id"`
	Through  time.Time      `json:"through"`
	AfterID  string         `json:"after_id"`
	Changes  []MemoryChange `json:"changes"`
}

// SaveMemoryChanges checks every change against its sources again before it keeps it. A change that names a place the
// person may not learn from is left out, whatever the model said.
func (db *Database) SaveMemoryChanges(ctx context.Context, userID string, in MemoryChanges) (int, error) {
	if len(in.Changes) > maxMemoryChanges || in.Through.IsZero() || len(in.AfterID) > 200 {
		return 0, ErrMemoryInvalid
	}
	learned := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireRefreshDeviceTx(ctx, tx, userID, in.DeviceID); err != nil {
			return err
		}
		if in.SpaceID != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, in.SpaceID, userID); err != nil {
				return err
			}
		}
		for _, change := range in.Changes {
			kept, err := saveMemoryChangeTx(ctx, tx, userID, in.SpaceID, change)
			if errors.Is(err, ErrMemoryInvalid) || errors.Is(err, ErrMemorySecretDetected) {
				continue
			}
			if err != nil {
				return err
			}
			if kept {
				learned++
			}
		}
		if err := saveMemoryReadTx(ctx, tx, userID, in.SpaceID, MemoryBatch{Through: in.Through, AfterID: in.AfterID}); err != nil {
			return err
		}
		if learned == 0 {
			return nil
		}
		return tellMemoryFactTx(ctx, tx, userID, in.SpaceID, in.SpaceID != "")
	})
	return learned, err
}

func requireRefreshDeviceTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
		return err
	}
	refresh, _, err := memoryRefreshTx(ctx, tx, userID)
	if err == nil && refresh.DeviceID != strings.TrimSpace(deviceID) {
		err = ErrSpaceForbidden
	}
	return err
}

func saveMemoryChangeTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, change MemoryChange) (bool, error) {
	sources, outside, err := checkedSourcesTx(ctx, tx, userID, spaceID, change.Sources)
	if err != nil {
		return false, err
	}
	switch change.Kind {
	case "learn":
		origin := "agent"
		if outside {
			origin = "website"
		}
		_, err = addMemoryFactTx(ctx, tx, userID, NewMemoryFact{SpaceID: spaceID, Shared: spaceID != "", Statement: change.Statement, Origin: origin,
			NeedsLook: outside, About: change.About, Sources: sources, ReplacesID: change.ReplacesID})
		return err == nil, err
	case "confirm":
		if outside {
			return false, ErrMemoryInvalid
		}
		_, err = tx.ExecContext(ctx, `UPDATE memory_facts SET confirmed_at=now() WHERE id=$1 AND owner_user_id=$2 AND shared=($3<>'') AND COALESCE(space_id,'')=$3`,
			change.FactID, userID, spaceID)
		return false, err
	case "offer":
		// A how-to never comes from the web, and never from a place where others can write.
		if outside || spaceID != "" {
			return false, ErrMemoryInvalid
		}
		return addMemoryOfferTx(ctx, tx, userID, change)
	}
	return false, ErrMemoryInvalid
}

// checkedSourcesTx keeps the sources that are really the person's and really open, and says whether any read the web.
func checkedSourcesTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, named []MemorySource) ([]MemorySource, bool, error) {
	if len(named) == 0 || len(named) > maxMemoryFactSource {
		return nil, false, ErrMemoryInvalid
	}
	out, outside := []MemorySource{}, false
	for _, source := range named {
		var err error
		if spaceID != "" {
			source.HappenedAt, err = sharedSourceTx(ctx, tx, userID, spaceID, source)
		} else {
			var web bool
			source.HappenedAt, web, err = ownSourceTx(ctx, tx, userID, source)
			outside = outside || web
		}
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrMemoryInvalid
		}
		if err != nil {
			return nil, false, err
		}
		out = append(out, source)
	}
	return out, outside, nil
}

func sharedSourceTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, source MemorySource) (at time.Time, err error) {
	open, err := countedTx(ctx, tx, `SELECT count(*) FROM misty_memory_places(ARRAY[$1]::text[]) WHERE remember AND kind=$2 AND place_id=$3`, spaceID, source.Kind, source.PlaceID)
	if err != nil {
		return at, err
	}
	if open == 0 {
		return at, ErrMemoryInvalid
	}
	switch source.Kind {
	case "channel":
		err = tx.QueryRowContext(ctx, `SELECT created_at FROM space_messages WHERE id=$1 AND conversation_id=$2 AND sender_user_id=$3`,
			source.ItemID, source.PlaceID, userID).Scan(&at)
	case "team":
		err = tx.QueryRowContext(ctx, `SELECT updated_at FROM space_tasks WHERE id=$1 AND team_id=$2 AND created_by_user_id=$3
			UNION ALL SELECT c.created_at FROM space_task_comments c JOIN space_tasks t ON t.id=c.task_id WHERE c.id=$1 AND t.team_id=$2 AND c.author_user_id=$3`,
			source.ItemID, source.PlaceID, userID).Scan(&at)
	default:
		err = tx.QueryRowContext(ctx, `SELECT updated_at FROM space_artifacts WHERE id=$1 AND created_by=$2 AND $3=''`,
			source.PlaceID, userID, source.ItemID).Scan(&at)
	}
	return at, err
}

func ownSourceTx(ctx context.Context, tx *sql.Tx, userID string, source MemorySource) (at time.Time, outside bool, err error) {
	var document, sources []byte
	switch source.Kind {
	case "chat":
		if err = tx.QueryRowContext(ctx, `SELECT document,COALESCE(taint_sources,'[]'::jsonb),taint_outside,state_at FROM owner_agent_turns
			WHERE id=$1 AND session_id=$2 AND owner_user_id=$3`, source.ItemID, source.PlaceID, userID).Scan(&document, &sources, &outside, &at); err == nil {
			outside = readSavedTurn(document, sources, outside).Outside
		}
	case "job":
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(taint_sources,'[]'::jsonb),taint_outside,COALESCE(finished_at,updated_at) FROM owner_bot_jobs
			WHERE id=$1 AND owner_user_id=$2 AND $3=''`, source.PlaceID, userID, source.ItemID).Scan(&sources, &outside, &at); err == nil {
			outside = readSavedTurn([]byte(`{}`), sources, outside).Outside
		}
	case "file":
		err = tx.QueryRowContext(ctx, `SELECT origin='website',updated_at FROM memory_files WHERE id=$1 AND owner_user_id=$2 AND $3=''`,
			source.PlaceID, userID, source.ItemID).Scan(&outside, &at)
	default:
		err = ErrMemoryInvalid
	}
	return at, outside, err
}

// FinishMemoryRefresh records what a refresh did, once.
func (db *Database) FinishMemoryRefresh(ctx context.Context, userID, deviceID string, failed bool, learned, tokens int) (*MemoryRefresh, error) {
	var out MemoryRefresh
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireRefreshDeviceTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		state := "nothing_new"
		if learned > 0 {
			state = "learned"
		}
		if failed {
			state = "failed"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE memory_refresh SET last_at=now(),last_state=$2,last_learned=$3,last_tokens=$4 WHERE user_id=$1`,
			userID, state, max(learned, 0), max(tokens, 0)); err != nil {
			return err
		}
		var err error
		if out, _, err = memoryRefreshTx(ctx, tx, userID); err != nil {
			return err
		}
		return tellMemoryTx(ctx, tx, userID)
	})
	return &out, err
}
