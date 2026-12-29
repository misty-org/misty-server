package db

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	rlsModeSetting = "app.rls_mode"
)

const (
	rlsModeService = "service"
)

func (db *Database) WithRLSContext(ctx context.Context, settings map[string]string, fn func(*sql.Tx) error) error {
	if db.Conn == nil {
		return errors.New("database connection is not initialized")
	}

	if access := runAccessFrom(ctx); access != nil {
		limited, err := access.settings(settings)
		if err != nil {
			return err
		}
		settings = limited
	}

	if joined, _ := ctx.Value(joinedTxKey{}).(*sql.Tx); joined != nil {
		if err := applyRLSSettings(ctx, joined, settings); err != nil {
			return err
		}
		return fn(joined)
	}

	tx, err := db.Conn.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}

	committed := false
	defer func() {
		if !committed {
			rollbackTx(tx)
		}
	}()

	if err := applyRLSSettings(ctx, tx, settings); err != nil {
		return err
	}

	if err := fn(tx); err != nil {
		return err
	}

	if err := commitWatched(ctx, tx); err != nil {
		return err
	}
	committed = true
	return nil
}

func applyRLSSettings(ctx context.Context, tx *sql.Tx, settings map[string]string) error {
	for key, value := range settings {
		if _, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, key, value); err != nil {
			return err
		}
	}
	return nil
}

type joinedTxKey struct{}

// Together does several changes in one transaction: all of them are kept, or none. Every call has to use the context fn is
// given, one after another, and the first error ends it.
func (db *Database) Together(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		return fn(context.WithValue(ctx, joinedTxKey{}, tx))
	})
}

type writeWatchKey struct{}

// WriteWatch sees whether anything done with its context was kept.
type WriteWatch struct{ kept atomic.Bool }

func WatchWrites(ctx context.Context) (context.Context, *WriteWatch) {
	watch := &WriteWatch{}
	return context.WithValue(ctx, writeWatchKey{}, watch), watch
}

// Kept also holds when nobody can say whether a change was kept.
func (w *WriteWatch) Kept() bool { return w.kept.Load() }

func commitWatched(ctx context.Context, tx *sql.Tx) error {
	watch, _ := ctx.Value(writeWatchKey{}).(*WriteWatch)
	if watch == nil {
		return tx.Commit()
	}
	var changed bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_current_xact_id_if_assigned() IS NOT NULL`).Scan(&changed); err != nil {
		return err
	}
	err := tx.Commit()
	var refused *pq.Error
	if changed && (err == nil || (!errors.As(err, &refused) && !errors.Is(err, sql.ErrTxDone))) {
		watch.kept.Store(true)
	}
	return err
}

func ServiceRLSSettings() map[string]string {
	return map[string]string{
		rlsModeSetting: rlsModeService,
	}
}

func sessionCreateRLSSettings(hash, user string) map[string]string {
	return accounts.SessionCreateScope(hash, user)
}
func userRLSSettings(user string) map[string]string { return accounts.UserScope(user) }
