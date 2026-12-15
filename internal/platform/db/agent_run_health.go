package db

import (
	"context"
	"database/sql"
)

// AgentRunHealth is an operator-only aggregate over both personal and Space
// runs. Read only timing and status columns. No principals or run IDs leave SQL.
type AgentRunHealth struct {
	Queued             int64 `json:"queued"`
	OldestQueueSeconds int64 `json:"oldest_queue_seconds"`
	LateDeliveries     int64 `json:"late_deliveries"`
	Unconfirmed24h     int64 `json:"unconfirmed_24h"`
	AbandonedLeases    int64 `json:"abandoned_leases"`
}

func (db *Database) AgentRunHealth(ctx context.Context) (AgentRunHealth, error) {
	var health AgentRunHealth
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
     SELECT count(*), GREATEST(0,floor(extract(epoch FROM now()-min(created_at))))::bigint,
        (SELECT count(*) FROM space_agent_requests WHERE state='answered' AND answered_at < now()-interval '30 seconds'),
        (SELECT count(*) FROM space_agent_requests WHERE state='unknown_outcome' AND answered_at >= now()-interval '24 hours'),
        (SELECT count(*) FROM space_agent_leases l WHERE l.message_id IS NOT NULL
           AND l.device_id IS NOT NULL AND l.granted_at < now()-interval '1 minute'
           AND NOT EXISTS(SELECT FROM device_presence p WHERE p.connection_id=l.connection_id AND p.user_id=l.user_id))
     FROM space_agent_queue`).Scan(&health.Queued, &health.OldestQueueSeconds, &health.LateDeliveries, &health.Unconfirmed24h, &health.AbandonedLeases)
	})
	return health, err
}
