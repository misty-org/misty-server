package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

const (
	// RunRequestTimeout is the longest a change with a key may take. Whoever asks again hears that it is still going on
	// for a little longer than that.
	RunRequestTimeout = time.Minute
	runRequestBusy    = 2 * RunRequestTimeout
	runRequestsKept   = 7 * 24 * time.Hour
	// MaxRunRequestKey is the longest key a computer may give a change.
	MaxRunRequestKey = 200
)

var (
	ErrRunRequestReused  = errors.New("the key was used for another request")
	ErrRunRequestGoing   = errors.New("the request is still going on")
	ErrRunRequestUnknown = errors.New("nobody can say whether the request was done")
)

// RunRequestKey names one change a run asks for. The whole family shares its keys.
type RunRequestKey struct {
	Run   *OwnerRun
	Key   string
	Route string
	Hash  string
}

func (k RunRequestKey) row() string { return k.Run.RootRunID + "/" + k.Key }

// RunRequestAnswer is what a change was answered with.
type RunRequestAnswer struct {
	Status      int
	ContentType string
	Body        []byte
}

// ClaimRunRequest lets a change through once. When it was done before, its answer comes back. When it is still going on,
// or nobody can say whether it was done, that is the error.
func (db *Database) ClaimRunRequest(ctx context.Context, key RunRequestKey) (*RunRequestAnswer, error) {
	var known *RunRequestAnswer
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		claimed, err := idsTx(ctx, tx, `INSERT INTO owner_run_requests(root_run_id,key,owner_user_id,route,body_hash,busy_until)
			VALUES($1,$2,$3,$4,$5,now()+make_interval(secs=>$6)) ON CONFLICT DO NOTHING RETURNING key`,
			key.Run.RootRunID, key.Key, key.Run.OwnerUserID, key.Route, key.Hash, runRequestBusy.Seconds())
		var missing *pq.Error
		if errors.As(err, &missing) && missing.Code == "23503" {
			return ErrRunPassInvalid
		}
		if err != nil || len(claimed) > 0 {
			return err
		}
		var route, hash, state string
		var going bool
		var sealed []byte
		answer := &RunRequestAnswer{}
		err = tx.QueryRowContext(ctx, `SELECT route,body_hash,state,busy_until>now(),status,content_type,answer FROM owner_run_requests
			WHERE root_run_id=$1 AND key=$2`, key.Run.RootRunID, key.Key).Scan(&route, &hash, &state, &going, &answer.Status, &answer.ContentType, &sealed)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// The first one failed and let go of the key just now.
			return ErrRunRequestGoing
		case err != nil:
			return err
		case route != key.Route || hash != key.Hash:
			return ErrRunRequestReused
		case state == "started" && going:
			return ErrRunRequestGoing
		case state != "done":
			return ErrRunRequestUnknown
		}
		if len(sealed) > 0 {
			// An answer nobody can open anymore still says that the change was made.
			if answer.Body, err = db.openAtRest("owner_run_requests", "answer", key.row(), sealed); err != nil {
				return ErrRunRequestUnknown
			}
		}
		known = answer
		return nil
	})
	return known, err
}

// KeepRunRequest remembers what a change was answered with. Without an answer it is one nobody can say anything about. An
// answer may hold a link or a code only the run may see, so it is sealed.
func (db *Database) KeepRunRequest(ctx context.Context, key RunRequestKey, answer *RunRequestAnswer) error {
	state, kept := "done", RunRequestAnswer{}
	var sealed []byte
	if answer == nil {
		state = "unknown"
	} else if kept = *answer; len(kept.Body) > 0 {
		var err error
		if sealed, err = db.sealAtRest("owner_run_requests", "answer", key.row(), kept.Body); err != nil {
			return err
		}
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE owner_run_requests SET state=$3,status=$4,content_type=$5,answer=$6 WHERE root_run_id=$1 AND key=$2`,
			key.Run.RootRunID, key.Key, state, kept.Status, kept.ContentType, Bytes(sealed))
		return err
	})
}

// ReleaseRunRequest lets go of the key of a change that wasn't made, so that it can be asked for again.
func (db *Database) ReleaseRunRequest(ctx context.Context, key RunRequestKey) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_run_requests WHERE root_run_id=$1 AND key=$2 AND state='started'`, key.Run.RootRunID, key.Key)
		return err
	})
}
