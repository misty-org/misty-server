package db

import (
	"context"
	"database/sql"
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
