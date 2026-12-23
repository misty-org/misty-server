package db

import (
	"context"
	"database/sql"
	"time"
)

const (
	EmailNewReports = "new_reports"

	reportsEmailEvery = time.Hour
)

// queueReportsEmailTx tells the server's owner that reports came in since the last such email, at
// most once an hour. Sent emails are forgotten after 30 days, so a report still open then is mentioned
// again. The email holds only counts, because it passes through an outside service.
func queueReportsEmailTx(ctx context.Context, tx *sql.Tx) error {
	owner := ServerOwnerEmail()
	if owner == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO email_outbox(kind,recipient,detail)
		SELECT 'new_reports',$1,jsonb_build_object('open_reports',count(*),'private_reports',count(*) FILTER (WHERE private),'last_seq',max(seq))
		FROM space_reports WHERE status='open'
		HAVING max(seq)>COALESCE((SELECT max((detail->>'last_seq')::bigint) FROM email_outbox WHERE kind='new_reports'),0)
			AND NOT EXISTS(SELECT 1 FROM email_outbox WHERE kind='new_reports' AND (state='pending' OR updated_at>now()-$2*interval '1 second'))
		ON CONFLICT DO NOTHING`, owner, reportsEmailEvery.Seconds())
	return err
}
