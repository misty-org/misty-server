package db

import (
	"context"
	"database/sql"
)

const (
	PushRelayAlertProbe  = "push_relay_key_changed"
	pushRelayAlertTitle  = "iPhone notices are paused"
	pushRelayAlertDetail = "The push relay knows this server by an earlier signing key. Re-link the server to the relay as its owner, or with POST /operator/v1/push-relay/link and the operator token."
)

func (db *Database) OpenPushRelayAlert(ctx context.Context) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO server_alerts(probe,title,detail) VALUES($1,$2,$3)
			ON CONFLICT(probe) DO UPDATE SET title=EXCLUDED.title,detail=EXCLUDED.detail,updated_at=now()`,
			PushRelayAlertProbe, pushRelayAlertTitle, pushRelayAlertDetail)
		return err
	})
}

func (db *Database) ClosePushRelayAlert(ctx context.Context) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM server_alerts WHERE probe=$1`, PushRelayAlertProbe)
		return err
	})
}
