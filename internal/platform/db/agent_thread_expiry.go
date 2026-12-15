package db

import (
	"context"
	"database/sql"
)

func (db *Database) ExpireAgentDecisions(ctx context.Context, instance string) ([]AgentDecision, error) {
	var expired []AgentDecision
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `WITH due AS (
    SELECT id FROM space_agent_requests
    WHERE state IN ('pending','answered') AND expires_at<=now() AND split_part(connection_id,'.',1)=$1
    ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)
    UPDATE space_agent_requests r SET state=CASE WHEN attempted_at IS NULL THEN 'expired' ELSE 'unknown_outcome' END,
      next_attempt=NULL,decision=CASE WHEN attempted_at IS NULL THEN NULL ELSE decision END
    FROM due WHERE r.id=due.id
    RETURNING r.id,thread_id,actor_id,message_id,invocation_id,request_id,client_nonce,state,connection_id,floor(extract(epoch from expires_at)*1000)::bigint`, instance)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a AgentDecision
			if err = rows.Scan(&a.ID, &a.ThreadID, &a.ActorID, &a.MessageID, &a.InvocationID, &a.RequestID, &a.ClientNonce, &a.State, &a.ConnectionID, &a.ExpiresAtMS); err != nil {
				return err
			}
			expired = append(expired, a)
		}
		return rows.Err()
	})
	return expired, err
}
