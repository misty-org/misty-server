package db

import (
	"context"
	"database/sql"
	"errors"
)

type OperatorSpace struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Members []string `json:"member_ids"`
}

func (db *Database) OperatorSpaceByID(ctx context.Context, spaceID string) (*OperatorSpace, error) {
	out := &OperatorSpace{ID: spaceID, Members: []string{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT name FROM spaces WHERE id=$1 AND lifecycle_state='active'`, spaceID).Scan(&out.Name); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT user_id FROM space_members WHERE space_id=$1 ORDER BY joined_at`, spaceID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			out.Members = append(out.Members, id)
		}
		rows.Close()
		return rows.Err()
	})
	return out, err
}

const maxSpaceMembers = 15

func requireSpaceMembersRoom(here int64, ownerLimit *int64) error {
	if here >= maxSpaceMembers || (ownerLimit != nil && here >= *ownerLimit) {
		return ErrSpacePeopleLimit
	}
	return nil
}
