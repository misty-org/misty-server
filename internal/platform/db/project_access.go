package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
)

var ErrProjectNotFound = errors.New("project not found")

type projectMember struct {
	spaceID string
	role    string
}

func projectMemberTx(ctx context.Context, tx *sql.Tx, projectID, userID string) (*projectMember, error) {
	member := &projectMember{}
	err := tx.QueryRowContext(ctx, `SELECT m.space_id,m.role FROM project_members m
		JOIN space_projects p ON p.id=m.project_id AND p.archived_at IS NULL
		WHERE m.project_id=$1 AND m.user_id=$2`, projectID, userID).Scan(&member.spaceID, &member.role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	_, err = memberAccessTx(ctx, tx, member.spaceID, userID)
	if errors.Is(err, ErrSpaceForbidden) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	return member, nil
}

func deviceKeyTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) ([]byte, bool, error) {
	var endpoint string
	var confirmed bool
	err := tx.QueryRowContext(ctx, `SELECT endpoint_id, confirmed_at IS NOT NULL FROM account_devices
		WHERE user_id=$1 AND device_id=$2`, userID, deviceID).Scan(&endpoint, &confirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	key, err := hex.DecodeString(endpoint)
	if err != nil {
		return nil, false, nil
	}
	return key, confirmed, nil
}
