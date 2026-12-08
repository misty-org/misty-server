package db

import (
	"context"
	"database/sql"
	"github.com/lib/pq"
)

func fillRequiredFieldsTx(ctx context.Context, tx *sql.Tx, projectID string, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value)
		SELECT t.space_id,t.id,f.id,f.default_value FROM space_tasks t JOIN space_project_fields f ON f.project_id=$1
		WHERE t.id=ANY($2) AND f.required AND f.default_value<>'' ON CONFLICT (task_id,field_id) DO NOTHING`, projectID, pq.Array(taskIDs))
	return err
}
