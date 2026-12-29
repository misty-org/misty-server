package db

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxWorkSyncItems       = 250
	MaxWorkSyncColumnBytes = 131072
)

var (
	ErrWorkSyncConflict = errors.New("work sync revision conflict")
	ErrWorkSyncInvalid  = errors.New("invalid work sync payload")
)

// AccountTopicWorkspaces says that the list of workspaces changed on one of the account's devices.
const AccountTopicWorkspaces = "workspaces"

type WorkSyncSnapshot struct {
	Revision   int64           `json:"revision"`
	Workspaces json.RawMessage `json:"workspaces"`
	UpdatedAt  *time.Time      `json:"updated_at,omitempty"`
}

func emptyWorkSyncSnapshot() *WorkSyncSnapshot {
	return &WorkSyncSnapshot{
		Revision:   0,
		Workspaces: json.RawMessage("[]"),
	}
}

func ValidateWorkSyncArray(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("[]"), nil
	}
	if len(trimmed) > MaxWorkSyncColumnBytes {
		return nil, ErrWorkSyncInvalid
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, ErrWorkSyncInvalid
	}
	if len(items) > MaxWorkSyncItems {
		return nil, ErrWorkSyncInvalid
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, ErrWorkSyncInvalid
	}
	if compact.Len() > MaxWorkSyncColumnBytes {
		return nil, ErrWorkSyncInvalid
	}
	return json.RawMessage(compact.Bytes()), nil
}

func scanWorkSyncRow(row *sql.Row) (*WorkSyncSnapshot, error) {
	var (
		rev        int64
		workspaces []byte
		updatedAt  time.Time
	)
	if err := row.Scan(
		&rev,
		&workspaces,
		&updatedAt,
	); err != nil {
		return nil, err
	}
	return &WorkSyncSnapshot{
		Revision:   rev,
		Workspaces: json.RawMessage(workspaces),
		UpdatedAt:  &updatedAt,
	}, nil
}

func selectWorkSyncTx(ctx context.Context, tx *sql.Tx, userID string) (*WorkSyncSnapshot, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT revision, workspaces, updated_at
		FROM user_work_sync
		WHERE user_id = $1
	`, userID)
	snap, err := scanWorkSyncRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return emptyWorkSyncSnapshot(), nil
	}
	return snap, err
}

func (db *Database) GetWorkSync(ctx context.Context, userID string) (*WorkSyncSnapshot, error) {
	var out *WorkSyncSnapshot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var err error
		out, err = selectWorkSyncTx(ctx, tx, userID)
		return err
	})
	return out, err
}

type PutWorkSyncInput struct {
	ExpectedRevision int64
	Workspaces       json.RawMessage
}

func (db *Database) PutWorkSync(
	ctx context.Context,
	userID string,
	in PutWorkSyncInput,
) (*WorkSyncSnapshot, error) {
	if in.ExpectedRevision < 0 {
		return nil, ErrWorkSyncInvalid
	}
	validWorkspaces, err := ValidateWorkSyncArray(in.Workspaces)
	if err != nil {
		return nil, err
	}

	var out *WorkSyncSnapshot
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO user_work_sync (
					user_id, revision, workspaces
				)
				VALUES ($1, 1, $2::jsonb)
				ON CONFLICT (user_id) DO NOTHING
				RETURNING revision, workspaces, updated_at
			`, userID, []byte(validWorkspaces))
		} else {
			row = tx.QueryRowContext(ctx, `
				UPDATE user_work_sync
				SET revision = revision + 1,
					workspaces = $3::jsonb,
					updated_at = now()
				WHERE user_id = $1 AND revision = $2
				RETURNING revision, workspaces, updated_at
			`, userID, in.ExpectedRevision, []byte(validWorkspaces))
		}
		snap, scanErr := scanWorkSyncRow(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			current, curErr := selectWorkSyncTx(ctx, tx, userID)
			if curErr != nil {
				return curErr
			}
			out = current
			return ErrWorkSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = snap
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicWorkspaces})
	})
	return out, err
}

// archiveSpaceWorkspacesTx puts away the workspaces a person had in a Space they are no longer in.
// They keep the Space's name, so they can still be read and restored into another Space. An empty
// userID means everyone's, for a Space that is deleted. A list that would grow past its limit is
// left as it is: the person's own devices put those away.
func archiveSpaceWorkspacesTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	rows, err := tx.QueryContext(ctx, `
		WITH put_away AS (
			SELECT w.user_id, (
				SELECT jsonb_agg(
					CASE WHEN item->>'spaceId' = $1 THEN
						(item - 'sleeping') || jsonb_build_object(
							'archived', true,
							'leftSpace', left(COALESCE((SELECT name FROM spaces WHERE id = $1), ''), 80),
							'lastActivityAt', (extract(epoch FROM clock_timestamp()) * 1000)::bigint
						)
					ELSE item END ORDER BY place)
				FROM jsonb_array_elements(w.workspaces) WITH ORDINALITY AS listed(item, place)
			) AS workspaces
			FROM user_work_sync w
			WHERE ($2 = '' OR w.user_id::text = $2)
			  AND w.workspaces @> jsonb_build_array(jsonb_build_object('spaceId', $1::text))
			FOR UPDATE OF w
		)
		UPDATE user_work_sync w
		SET revision = w.revision + 1, workspaces = p.workspaces, updated_at = now()
		FROM put_away p
		WHERE w.user_id = p.user_id AND octet_length(p.workspaces::text) <= $3
		RETURNING w.user_id
	`, spaceID, userID, MaxWorkSyncColumnBytes)
	if err != nil {
		return err
	}
	owners := []string{}
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			rows.Close()
			return err
		}
		owners = append(owners, owner)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, owner := range owners {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: owner, Topic: AccountTopicWorkspaces}); err != nil {
			return err
		}
	}
	return nil
}
